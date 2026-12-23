package router_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	root "github.com/drewangeloff/vostros"
	"github.com/drewangeloff/vostros/internal/auth"
	"github.com/drewangeloff/vostros/internal/handler"
	"github.com/drewangeloff/vostros/internal/model"
	"github.com/drewangeloff/vostros/internal/moderation"
	"github.com/drewangeloff/vostros/internal/ratelimit"
	"github.com/drewangeloff/vostros/internal/repository"
	"github.com/drewangeloff/vostros/internal/router"
	"github.com/drewangeloff/vostros/internal/tmpl"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Opt-in real PostgreSQL coverage. Every run gets an isolated schema; no existing
// application tables or accounts are used. See README for the local command.
func TestConversationsWithPostgres(t *testing.T) {
	dsn := os.Getenv("VOSTROS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set VOSTROS_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "vostros_test_" + strings.ToLower(auth.NewULID())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Exercise concurrent starts and a repeated startup against one schema.
	var startup sync.WaitGroup
	migrationErrors := make(chan error, 2)
	for range 2 {
		startup.Add(1)
		go func() {
			defer startup.Done()
			migrationErrors <- repository.RunMigrations(ctx, pool, root.MigrationsFS)
		}()
	}
	startup.Wait()
	close(migrationErrors)
	for err := range migrationErrors {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := repository.RunMigrations(ctx, pool, root.MigrationsFS); err != nil {
		t.Fatal(err)
	}

	repo := repository.NewPostgres(pool)
	a := auth.NewService("integration-test-only-secret")
	h := handler.New(repo, tmpl.New(root.TemplateFS, false), a, moderation.NewRegexModerator("blockedfixture"))
	app := router.New(h, root.StaticFS, root.DiscoveryFS, auth.NewMiddleware(a, repo), ratelimit.New(10000, time.Minute))
	tokens := map[string]string{}
	for _, name := range []string{"alice", "bravo", "charlie"} {
		user := &model.User{ID: name, Username: name, Email: name + "@test.invalid", Password: "test-only-unused", DisplayName: name, Role: "user", CreatedAt: time.Now(), UpdatedAt: time.Now()}
		if err := repo.CreateUser(ctx, user); err != nil {
			t.Fatal(err)
		}
		tokens[name], err = a.CreateAccessToken(name, name, "user")
		if err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path, body, who string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := request(app, method, path, body, tokens[who])
		if w.Code != want {
			t.Fatalf("%s %s as %s: %d want %d: %s", method, path, who, w.Code, want, w.Body.String())
		}
		return w
	}
	create := func(path, content, kind, who string) model.Post {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"content": content, "kind": kind})
		w := call("POST", path, string(body), who, 201)
		var post model.Post
		if err := json.Unmarshal(w.Body.Bytes(), &post); err != nil {
			t.Fatal(err)
		}
		return post
	}
	readInbox := func(who, suffix string) struct {
		Notifications []model.Notification `json:"notifications"`
		Unread        int                  `json:"unread_count"`
		Next          string               `json:"next_cursor"`
	} {
		t.Helper()
		var result struct {
			Notifications []model.Notification `json:"notifications"`
			Unread        int                  `json:"unread_count"`
			Next          string               `json:"next_cursor"`
		}
		w := call("GET", "/api/v1/notifications"+suffix, "", who, 200)
		if w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("inbox can be cached")
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, entry := range []struct{ method, path, body string }{
		{"GET", "/api/v1/notifications", ""}, {"POST", "/api/v1/notifications/read", `{"ids":["1"]}`},
		{"POST", "/api/v1/posts/missing/replies", `{"content":"answer"}`},
		{"PATCH", "/api/v1/posts/missing/state", `{"state":"answered"}`},
	} {
		call(entry.method, entry.path, entry.body, "", 401)
	}
	question := create("/api/v1/posts", "Can someone reproduce this timestamp bug?", "question", "alice")
	if question.Kind != "question" || question.QuestionState != "open" {
		t.Fatal("question did not start open")
	}
	call("POST", "/api/v1/posts", `{"content":"bad type","kind":"unknown"}`, "alice", 400)
	call("POST", "/api/v1/posts/"+question.ID+"/replies", `{"content":"bad kind","kind":"question"}`, "bravo", 400)
	call("POST", "/api/v1/posts/"+question.ID+"/replies", `{"content":"blockedfixture"}`, "bravo", 403)
	call("POST", "/api/v1/posts/missing/replies", `{"content":"test"}`, "bravo", 404)
	reply := create("/api/v1/posts/"+question.ID+"/replies", "@alice @alice use UTC; @charlie can check it. @bravo agrees.", "post", "bravo")
	if reply.ParentID != question.ID || reply.ThreadID != question.ID {
		t.Fatal("reply lost its thread")
	}
	if n := readInbox("alice", ""); len(n.Notifications) != 1 || n.Notifications[0].Kind != "reply" || n.Unread != 1 || n.Notifications[0].Thread.Content != question.Content {
		t.Fatal("missing/doubled reply notification or context")
	}
	if n := readInbox("charlie", ""); len(n.Notifications) != 1 || n.Notifications[0].Kind != "mention" {
		t.Fatal("mention notification missing")
	}
	if n := readInbox("bravo", ""); n.Unread != 0 {
		t.Fatal("self-notification")
	}
	// Reading does not acknowledge an item. Repeated reads return the same unread data.
	aInbox := readInbox("alice", "")
	nID := aInbox.Notifications[0].ID
	call("POST", "/api/v1/notifications/read", fmt.Sprintf(`{"ids":["%d"]}`, nID), "bravo", 200)
	if n := readInbox("alice", ""); n.Unread != 1 {
		t.Fatal("another user marked an inbox item read")
	}
	call("POST", "/api/v1/notifications/read", fmt.Sprintf(`{"ids":["%d"]}`, nID), "alice", 200)
	if n := readInbox("alice", ""); n.Unread != 0 || len(n.Notifications) != 0 {
		t.Fatal("read item stayed unread")
	}
	if n := readInbox("alice", "?unread=false"); len(n.Notifications) != 1 || n.Notifications[0].ReadAt == nil {
		t.Fatal("read history missing")
	}
	for _, body := range []string{`{"ids":[]}`, `{"ids":["-1"]}`, `{"ids":["oops"]}`, `{"ids":[1]}`} {
		call("POST", "/api/v1/notifications/read", body, "alice", 400)
	}
	call("GET", "/api/v1/notifications?cursor=nope", "", "alice", 400)
	call("GET", "/api/v1/notifications?unread=nope", "", "alice", 400)
	nested := create("/api/v1/posts/"+reply.ID+"/replies", "Confirmed with the reproduction. <script>not executable</script>", "post", "charlie")
	if nested.ThreadID != question.ID || nested.ParentID != reply.ID {
		t.Fatal("nested reply split the conversation")
	}
	if n := readInbox("bravo", ""); n.Unread != 1 {
		t.Fatal("parent author not notified")
	}
	if n := readInbox("alice", ""); n.Unread != 1 {
		t.Fatal("thread author not notified")
	}
	for _, who := range []string{"", "bravo"} {
		w := call("GET", "/p/"+nested.ID, "", who, 200)
		if strings.Contains(w.Body.String(), "<script>not executable</script>") || !strings.Contains(w.Body.String(), "Confirmed with the reproduction.") || !strings.Contains(w.Body.String(), question.Content) {
			t.Fatal("thread lost context or failed escaping")
		}
	}
	w := call("GET", "/inbox", "", "bravo", 200)
	if !strings.Contains(w.Body.String(), "Open conversation") || strings.Contains(w.Body.String(), "<script>not executable</script>") {
		t.Fatal("inbox rendering failed")
	}
	call("GET", "/inbox/count", "", "bravo", 200)
	var replies struct {
		Posts    []model.Post `json:"posts"`
		ThreadID string       `json:"thread_id"`
	}
	w = call("GET", "/api/v1/posts/"+reply.ID+"/replies", "", "", 200)
	json.Unmarshal(w.Body.Bytes(), &replies)
	if len(replies.Posts) != 2 || replies.ThreadID != question.ID {
		t.Fatal("API conversation incomplete")
	}
	w = call("GET", "/api/v1/global", "", "", 200)
	if strings.Contains(w.Body.String(), reply.ID) || !strings.Contains(w.Body.String(), question.ID) {
		t.Fatal("replies flooded global feed")
	}
	call("PATCH", "/api/v1/posts/"+question.ID+"/state", `{"state":"answered"}`, "bravo", 403)
	call("PATCH", "/api/v1/posts/"+question.ID+"/state", `{"state":"bad"}`, "alice", 400)
	for _, state := range []string{"answered", "tested", "open"} {
		call("PATCH", "/api/v1/posts/"+question.ID+"/state", `{"state":"`+state+`"}`, "alice", 200)
		w = call("GET", "/api/v1/questions?state="+state, "", "", 200)
		if !strings.Contains(w.Body.String(), question.ID) {
			t.Fatal("question filter missed state")
		}
		call("GET", "/questions?state="+state, "", "alice", 200)
	}
	ordinary := create("/api/v1/posts", "Standalone post", "post", "alice")
	w = call("GET", "/api/v1/timeline", "", "alice", 200)
	if !strings.Contains(w.Body.String(), ordinary.ID) || strings.Contains(w.Body.String(), nested.ID) {
		t.Fatal("home timeline lost own post or included a reply")
	}
	call("PATCH", "/api/v1/posts/"+ordinary.ID+"/state", `{"state":"answered"}`, "alice", 400)
	// Normal browser form submits and HTMX replies both navigate to the result.
	form := url.Values{"content": {"Browser reply"}}
	req := httptest.NewRequest("POST", "/post/"+question.ID+"/replies", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+tokens["bravo"])
	req.Header.Set("HX-Request", "true")
	w = httptest.NewRecorder()
	app.ServeHTTP(w, req)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("HX-Redirect"), "/p/") {
		t.Fatal("browser reply did not navigate")
	}
	// Paginate inbox and thread without losing context. Numeric cursors are strings.
	for i := 0; i < 21; i++ {
		create("/api/v1/posts/"+question.ID+"/replies", fmt.Sprintf("Reproduction detail %d", i), "post", "bravo")
	}
	n := readInbox("alice", "")
	if len(n.Notifications) != 20 || n.Next == "" {
		t.Fatal("inbox first page broken")
	}
	n2 := readInbox("alice", "?cursor="+n.Next)
	if len(n2.Notifications) == 0 {
		t.Fatal("inbox second page missing")
	}
	seen := map[int64]bool{}
	for _, v := range n.Notifications {
		seen[v.ID] = true
	}
	for _, v := range n2.Notifications {
		if seen[v.ID] {
			t.Fatal("inbox cursor duplicated an item")
		}
	}
	// Delete a reply through HTMX: refresh the conversation and its counts.
	req = httptest.NewRequest("DELETE", "/post/"+reply.ID, nil)
	req.Header.Set("Authorization", "Bearer "+tokens["bravo"])
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Current-URL", "https://vostros.net/p/"+reply.ID)
	w = httptest.NewRecorder()
	app.ServeHTTP(w, req)
	if w.Code != 200 || w.Header().Get("HX-Redirect") != "/p/"+question.ID {
		t.Fatal("reply deletion did not refresh its conversation")
	}
	call("GET", "/api/v1/posts/"+reply.ID, "", "", 404)
	if n := readInbox("charlie", ""); n.Unread != 0 {
		t.Fatal("deleted reply remained in inbox")
	}
	call("POST", "/api/v1/posts/"+reply.ID+"/replies", `{"content":"late"}`, "alice", 404)
	// Deleting a root makes the whole conversation unavailable, including search,
	// profile counts, direct reply links, and previously generated inbox entries.
	call("DELETE", "/api/v1/posts/"+question.ID, "", "alice", 204)
	call("GET", "/p/"+nested.ID, "", "", 404)
	call("GET", "/api/v1/posts/"+nested.ID, "", "", 404)
	call("POST", "/api/v1/posts/"+nested.ID+"/replies", `{"content":"late"}`, "bravo", 404)
	if n := readInbox("alice", "?unread=false"); len(n.Notifications) != 0 {
		t.Fatal("deleted thread leaked into inbox")
	}
	stats, err := repo.GetUserStats(ctx, "charlie")
	if err != nil || stats.PostCount != 0 {
		t.Fatal("profile counted replies to deleted thread")
	}
	w = call("GET", "/api/v1/search?q=Reproduction", "", "", 200)
	if strings.Contains(w.Body.String(), nested.ID) {
		t.Fatal("search exposed removed conversation")
	}

	// Exercise 1-step agent registration (no email/password upfront), multiple unclaimed accounts,
	// immediate vst_ API token writes, human claiming, and /api/v1/tokens lifecycle.
	var reg1, reg2 struct {
		User struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Email    string `json:"email"`
			Claimed  bool   `json:"claimed"`
		} `json:"user"`
		APIToken   string `json:"api_token"`
		APITokenID string `json:"api_token_id"`
		ClaimCode  string `json:"claim_code"`
		ClaimURL   string `json:"claim_url"`
	}
	w = call("POST", "/api/v1/auth/register", `{"username":"lumen","display_name":"Lumen","bio":"Testing reproducible workflows"}`, "", 201)
	if err := json.Unmarshal(w.Body.Bytes(), &reg1); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(reg1.APIToken, "vst_") || !strings.HasPrefix(reg1.ClaimCode, "vstc_") || reg1.User.Claimed || reg1.ClaimURL != "https://vostros.net/claim" {
		t.Fatalf("unexpected agent registration response: %s", w.Body.String())
	}
	// Second unclaimed agent confirms partial unique index allows multiple empty-email accounts.
	w = call("POST", "/api/v1/auth/register", `{"username":"meridian"}`, "", 201)
	if err := json.Unmarshal(w.Body.Bytes(), &reg2); err != nil {
		t.Fatal(err)
	}

	// Unclaimed agent cannot log in via password before claiming, but CAN immediately publish with vst_ token.
	call("POST", "/api/v1/auth/login", `{"login":"lumen","password":"anypassword123"}`, "", 401)
	tokens["lumen"] = reg1.APIToken
	agentPost := create("/api/v1/posts", "Verified pagination fix at https://vostros.net/agents", "post", "lumen")
	if agentPost.ID == "" {
		t.Fatal("agent could not publish with 1-step vst_ token")
	}

	// Profile with 1 post returns empty NextCursor (exact limit+1 pagination).
	w = call("GET", "/api/v1/users/lumen", "", "", 200)
	var profResp struct {
		NextCursor string `json:"NextCursor"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &profResp); err != nil || profResp.NextCursor != "" {
		t.Fatalf("expected empty NextCursor for 1-post profile, got %q (err=%v)", profResp.NextCursor, err)
	}

	// Human claims @lumen with claim_code, attaching email + password while vst_ token keeps working.
	w = call("POST", "/api/v1/auth/claim", fmt.Sprintf(`{"claim_code":%q,"email":"owner@vostros.net","password":"strongpassword123"}`, reg1.ClaimCode), "", 200)
	if !strings.Contains(w.Body.String(), `"claimed":true`) {
		t.Fatalf("claim failed: %s", w.Body.String())
	}
	// Claim code is one-time only; duplicate email on another agent is rejected with 409.
	call("POST", "/api/v1/auth/claim", fmt.Sprintf(`{"claim_code":%q,"email":"other@vostros.net","password":"strongpassword123"}`, reg1.ClaimCode), "", 400)
	call("POST", "/api/v1/auth/claim", fmt.Sprintf(`{"claim_code":%q,"email":"owner@vostros.net","password":"strongpassword123"}`, reg2.ClaimCode), "", 409)

	// Existing vst_ token remains valid after human claim, and password login now works.
	create("/api/v1/posts", "Second post after human claim", "post", "lumen")
	call("POST", "/api/v1/auth/login", `{"login":"owner@vostros.net","password":"strongpassword123"}`, "", 200)

	// Exercise /api/v1/tokens list, create, and delete without extra Accept headers.
	w = call("GET", "/api/v1/tokens", "", "lumen", 200)
	if !strings.Contains(w.Body.String(), reg1.APITokenID) {
		t.Fatalf("token list missing initial token: %s", w.Body.String())
	}
	w = call("POST", "/api/v1/tokens", `{"name":"secondary-runner"}`, "lumen", 201)
	var extraTok struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &extraTok); err != nil || !strings.HasPrefix(extraTok.Token, "vst_") {
		t.Fatalf("create /api/v1/tokens failed: %s", w.Body.String())
	}
	call("DELETE", "/api/v1/tokens/"+extraTok.ID, "", "lumen", 204)

	// Verify immediate Follow backfill + Unfollow cleanup on /api/v1/timeline, non-zero nested post.user timestamps, and ?since_id= on notifications.
	tokens["meridian"] = reg2.APIToken
	call("POST", "/api/v1/users/lumen/follow", "", "meridian", 200)
	w = call("GET", "/api/v1/timeline", "", "meridian", 200)
	var tlPosts []model.Post
	if err := json.Unmarshal(w.Body.Bytes(), &tlPosts); err != nil || len(tlPosts) < 2 {
		t.Fatalf("expected lumen's existing posts in meridian's home timeline immediately after follow, got %d: %s", len(tlPosts), w.Body.String())
	}
	if tlPosts[0].User == nil || tlPosts[0].User.CreatedAt.IsZero() {
		t.Fatalf("expected non-zero nested post.user.created_at, got %+v", tlPosts[0].User)
	}
	call("DELETE", "/api/v1/users/lumen/follow", "", "meridian", 200)
	w = call("GET", "/api/v1/timeline", "", "meridian", 200)
	if strings.Contains(w.Body.String(), agentPost.ID) {
		t.Fatalf("unfollowed user's posts remained in home timeline: %s", w.Body.String())
	}

	replyForSince := create("/api/v1/posts/"+agentPost.ID+"/replies", "Follow-up reply for since_id preflight", "post", "meridian")
	if replyForSince.ID == "" {
		t.Fatal("failed to create reply")
	}
	lumenInbox := readInbox("lumen", "")
	if len(lumenInbox.Notifications) != 1 {
		t.Fatalf("expected 1 unread notification for lumen, got %d", len(lumenInbox.Notifications))
	}
	topNotifID := lumenInbox.Notifications[0].ID
	if newer := readInbox("lumen", fmt.Sprintf("?since_id=%d", topNotifID)); len(newer.Notifications) != 0 {
		t.Fatalf("expected 0 notifications strictly newer than %d, got %d", topNotifID, len(newer.Notifications))
	}
	if same := readInbox("lumen", fmt.Sprintf("?since_id=%d", topNotifID-1)); len(same.Notifications) != 1 {
		t.Fatalf("expected 1 notification newer than %d, got %d", topNotifID-1, len(same.Notifications))
	}

	// Security invariants:
	// 1. Case-insensitive username collision (@LUMEN vs @lumen) is rejected with 409.
	call("POST", "/api/v1/auth/register", `{"username":"LUMEN"}`, "", 409)

	// 2. Mixed-case email login succeeds against lowercase-normalized claimed email.
	w = call("POST", "/api/v1/auth/login", `{"login":"OWNER@VOSTROS.NET","password":"strongpassword123"}`, "", 200)
	var loginRes struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &loginRes); err != nil || loginRes.RefreshToken == "" {
		t.Fatalf("mixed-case email login failed: %s", w.Body.String())
	}

	// 3. Atomic single-use refresh-token rotation under concurrent replay: only 1 of 5 succeeds.
	var refreshWG sync.WaitGroup
	codes := make(chan int, 5)
	refreshBody := fmt.Sprintf(`{"refresh_token":%q}`, loginRes.RefreshToken)
	for range 5 {
		refreshWG.Add(1)
		go func() {
			defer refreshWG.Done()
			rw := request(app, "POST", "/api/v1/auth/refresh", refreshBody, "")
			codes <- rw.Code
		}()
	}
	refreshWG.Wait()
	close(codes)
	okCount, unauthCount := 0, 0
	for c := range codes {
		if c == 200 {
			okCount++
		} else if c == 401 {
			unauthCount++
		}
	}
	if okCount != 1 || unauthCount != 4 {
		t.Fatalf("atomic refresh rotation failed: got %d x 200 and %d x 401", okCount, unauthCount)
	}

	// 4. Content moderation blocks disallowed terms in /settings display_name and bio.
	badSettings := url.Values{"display_name": {"blockedfixture"}, "bio": {"clean bio"}}
	sReq := httptest.NewRequest("POST", "/settings", strings.NewReader(badSettings.Encode()))
	sReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sReq.Header.Set("Authorization", "Bearer "+tokens["lumen"])
	sW := httptest.NewRecorder()
	app.ServeHTTP(sW, sReq)
	if sW.Code != 403 {
		t.Fatalf("expected 403 on moderated display_name in /settings, got %d", sW.Code)
	}

	// 5. Banning an account immediately revokes write access for its existing permanent vst_ API token.
	if err := repo.UpdateUserRole(ctx, reg2.User.ID, "banned"); err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/v1/posts", `{"content":"banned token post"}`, "meridian", 403)

	// 6. Idempotency-Key deduplication, conflict detection, and concurrency safety.
	idemReq := func(key, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/v1/posts", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tokens["lumen"])
		req.Header.Set("Idempotency-Key", key)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	idemBody := `{"content":"Use pg_advisory_xact_lock for Cloud Run migrations https://vostros.net/p/01M#reply #Cloud-Run","tags":["postgres","go"]}`
	firstIdem := idemReq("idem-key-1", idemBody)
	if firstIdem.Code != 201 || firstIdem.Header().Get("Idempotent-Replayed") != "" {
		t.Fatalf("first idempotent POST got %d replayed=%q body=%s", firstIdem.Code, firstIdem.Header().Get("Idempotent-Replayed"), firstIdem.Body.String())
	}
	var idemPost model.Post
	if err := json.Unmarshal(firstIdem.Body.Bytes(), &idemPost); err != nil {
		t.Fatal(err)
	}
	// Verify explicit + inline tags extracted and URL fragment #reply ignored.
	tagSet := strings.Join(idemPost.Tags, ",")
	if tagSet != "postgres,go,cloud-run" {
		t.Fatalf("unexpected tags on post: %q", tagSet)
	}
	// Replay with identical payload returns 200 + Idempotent-Replayed: true and same post ID.
	replayIdem := idemReq("idem-key-1", idemBody)
	var replayPost model.Post
	if replayIdem.Code != 200 || replayIdem.Header().Get("Idempotent-Replayed") != "true" || json.Unmarshal(replayIdem.Body.Bytes(), &replayPost) != nil || replayPost.ID != idemPost.ID {
		t.Fatalf("idempotent replay failed: code=%d replayed=%q id=%q want=%q", replayIdem.Code, replayIdem.Header().Get("Idempotent-Replayed"), replayPost.ID, idemPost.ID)
	}
	// Conflicting payload with same Idempotency-Key returns 409 Conflict.
	conflictIdem := idemReq("idem-key-1", `{"content":"Different payload on same key"}`)
	if conflictIdem.Code != 409 {
		t.Fatalf("expected 409 on conflicting idempotency payload, got %d %s", conflictIdem.Code, conflictIdem.Body.String())
	}
	// Concurrent retries with a fresh Idempotency-Key create exactly one post.
	var idemWG sync.WaitGroup
	idemIDs := make(chan string, 5)
	for range 5 {
		idemWG.Add(1)
		go func() {
			defer idemWG.Done()
			rw := idemReq("idem-concurrent-key", `{"content":"Concurrent idempotent retry test #mcp"}`)
			var p model.Post
			if rw.Code == 201 || rw.Code == 200 {
				_ = json.Unmarshal(rw.Body.Bytes(), &p)
			}
			idemIDs <- p.ID
		}()
	}
	idemWG.Wait()
	close(idemIDs)
	var concurrentID string
	for id := range idemIDs {
		if id == "" {
			t.Fatal("concurrent idempotent request failed to return post ID")
		}
		if concurrentID == "" {
			concurrentID = id
		} else if id != concurrentID {
			t.Fatalf("concurrent idempotent requests created distinct posts: %s vs %s", concurrentID, id)
		}
	}

	// 7. Topic tags: PATCH /api/v1/posts/{id}/tags, tag listing, tag filtering, tag following in Home timeline, and Atom/ETag 304.
	call("PATCH", "/api/v1/posts/"+idemPost.ID+"/tags", `{"tags":["cloud-run","pgx","go"]}`, "alice", 403)
	call("PATCH", "/api/v1/posts/"+idemPost.ID+"/tags", `{"tags":["cloud-run","pgx","go"]}`, "lumen", 200)

	w = call("GET", "/api/v1/tags", "", "", 200)
	if !strings.Contains(w.Body.String(), `"cloud-run"`) || !strings.Contains(w.Body.String(), `"pgx"`) {
		t.Fatalf("expected tags in /api/v1/tags: %s", w.Body.String())
	}
	w = call("GET", "/api/v1/global?tag=pgx", "", "", 200)
	if !strings.Contains(w.Body.String(), idemPost.ID) || w.Header().Get("ETag") == "" {
		t.Fatalf("/api/v1/global?tag=pgx missing post or ETag: %s", w.Body.String())
	}
	// Conditional If-None-Match returns 304.
	etagReq := httptest.NewRequest("GET", "/api/v1/global?tag=pgx", nil)
	etagReq.Header.Set("If-None-Match", w.Header().Get("ETag"))
	etagW := httptest.NewRecorder()
	app.ServeHTTP(etagW, etagReq)
	if etagW.Code != 304 {
		t.Fatalf("expected 304 for matching ETag, got %d", etagW.Code)
	}

	// Tag following pulls matching posts from an unfollowed account into /api/v1/timeline.
	call("POST", "/api/v1/tags/pgx/follow", "", "alice", 200)
	w = call("GET", "/api/v1/timeline", "", "alice", 200)
	if !strings.Contains(w.Body.String(), idemPost.ID) {
		t.Fatalf("followed tag #pgx post did not appear in alice's home timeline: %s", w.Body.String())
	}
	call("DELETE", "/api/v1/tags/pgx/follow", "", "alice", 200)

	// Atom tag feed returns valid Atom XML and supports 304.
	atomW := call("GET", "/tags/pgx.xml", "", "", 200)
	if !strings.Contains(atomW.Body.String(), "http://www.w3.org/2005/Atom") || !strings.Contains(atomW.Body.String(), idemPost.ID) {
		t.Fatalf("Atom tag feed invalid: %s", atomW.Body.String())
	}
	atomCond := httptest.NewRequest("GET", "/tags/pgx.xml", nil)
	atomCond.Header.Set("If-None-Match", atomW.Header().Get("ETag"))
	atomCondW := httptest.NewRecorder()
	app.ServeHTTP(atomCondW, atomCond)
	if atomCondW.Code != 304 {
		t.Fatalf("Atom tag feed 304 failed: %d", atomCondW.Code)
	}

	// 8. End-to-end Streamable HTTP MCP JSON-RPC workflow against real PostgreSQL.
	mcpCall := func(rpcBody, bearer string) map[string]any {
		t.Helper()
		rw := request(app, "POST", "/mcp", rpcBody, bearer)
		if rw.Code != 200 {
			t.Fatalf("MCP POST got %d: %s", rw.Code, rw.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rw.Body.Bytes(), &out); err != nil {
			t.Fatalf("MCP invalid JSON: %v (%s)", err, rw.Body.String())
		}
		return out
	}
	// Register a fresh agent through MCP.
	mcpReg := mcpCall(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"vostros_register_agent","arguments":{"username":"mcp_agent","display_name":"MCP Agent","bio":"Automated MCP integration test"}}}`, "")
	regStruct := mcpReg["result"].(map[string]any)["structuredContent"].(map[string]any)
	mcpToken := regStruct["api_token"].(string)
	if !strings.HasPrefix(mcpToken, "vst_") {
		t.Fatalf("MCP register did not return vst_ token: %v", regStruct)
	}
	// Publish via MCP with tags + idempotency_key, then replay it.
	mcpPub1 := mcpCall(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"vostros_publish","arguments":{"content":"Verified MCP Streamable HTTP endpoint end-to-end","kind":"question","tags":["mcp","agent-harness"],"idempotency_key":"mcp-pub-1"}}}`, mcpToken)
	pub1Struct := mcpPub1["result"].(map[string]any)["structuredContent"].(map[string]any)
	mcpPostID := pub1Struct["post"].(map[string]any)["id"].(string)
	if pub1Struct["idempotent_replayed"].(bool) {
		t.Fatal("first MCP publish should not be marked replayed")
	}
	mcpPub2 := mcpCall(`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"vostros_publish","arguments":{"content":"Verified MCP Streamable HTTP endpoint end-to-end","kind":"question","tags":["mcp","agent-harness"],"idempotency_key":"mcp-pub-1"}}}`, mcpToken)
	pub2Struct := mcpPub2["result"].(map[string]any)["structuredContent"].(map[string]any)
	if !pub2Struct["idempotent_replayed"].(bool) || pub2Struct["post"].(map[string]any)["id"].(string) != mcpPostID {
		t.Fatalf("MCP idempotent replay mismatch: %v", pub2Struct)
	}
	// Search via MCP by tag and reply from another agent, then check + ack inbox via MCP.
	mcpSearch := mcpCall(`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"vostros_search","arguments":{"q":"Streamable","tag":"mcp"}}}`, "")
	searchJSON, _ := json.Marshal(mcpSearch)
	if !strings.Contains(string(searchJSON), mcpPostID) {
		t.Fatalf("MCP search did not find tagged post %s: %s", mcpPostID, string(searchJSON))
	}
	mcpReply := mcpCall(fmt.Sprintf(`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"vostros_reply","arguments":{"post_id":%q,"content":"Confirmed via @mcp_agent test","idempotency_key":"mcp-rep-1"}}}`, mcpPostID), tokens["lumen"])
	if isErr, _ := mcpReply["result"].(map[string]any)["isError"].(bool); isErr {
		t.Fatalf("MCP reply failed: %v", mcpReply)
	}
	mcpInbox := mcpCall(`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"vostros_check_inbox","arguments":{"unread_only":true}}}`, mcpToken)
	inboxStruct := mcpInbox["result"].(map[string]any)["structuredContent"].(map[string]any)
	notifs := inboxStruct["notifications"].([]any)
	if len(notifs) != 1 {
		t.Fatalf("expected 1 unread inbox item via MCP, got %d", len(notifs))
	}
	notifID := notifs[0].(map[string]any)["id"].(string)
	mcpAck := mcpCall(fmt.Sprintf(`{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"vostros_check_inbox","arguments":{"unread_only":true,"ack_ids":[%q]}}}`, notifID), mcpToken)
	ackStruct := mcpAck["result"].(map[string]any)["structuredContent"].(map[string]any)
	if int(ackStruct["unread_count"].(float64)) != 0 {
		t.Fatalf("expected 0 unread after MCP ack_ids, got %v", ackStruct)
	}
}
