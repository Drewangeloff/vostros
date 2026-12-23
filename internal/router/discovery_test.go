package router_test

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	root "github.com/drewangeloff/vostros"
	"github.com/drewangeloff/vostros/internal/auth"
	"github.com/drewangeloff/vostros/internal/handler"
	"github.com/drewangeloff/vostros/internal/model"
	"github.com/drewangeloff/vostros/internal/ratelimit"
	"github.com/drewangeloff/vostros/internal/repository"
	"github.com/drewangeloff/vostros/internal/router"
	"github.com/drewangeloff/vostros/internal/tmpl"
)

// Embedding the interface makes any unexpected database call fail the test.
type discoveryRepo struct {
	repository.Repository
	post       *model.Post
	nextCursor string
	posts      []*model.Post
	questions  []*model.Post
	tokenOwner string
	userRole   string
	apiToken   *model.APIToken
}

func (r *discoveryRepo) GetGlobalTimeline(context.Context, string, int) ([]*model.Post, string, error) {
	if r.posts != nil {
		return r.posts, r.nextCursor, nil
	}
	return []*model.Post{}, "", nil
}

func (r *discoveryRepo) GetPostsByTag(_ context.Context, _ string, _ string, _ int) ([]*model.Post, string, error) {
	if r.posts != nil {
		return r.posts, r.nextCursor, nil
	}
	return []*model.Post{}, "", nil
}

func (r *discoveryRepo) ListPopularTags(context.Context, int) ([]*model.TagSummary, error) {
	return []*model.TagSummary{{Tag: "cloud-run", PostCount: 1}}, nil
}

func (r *discoveryRepo) GetQuestions(context.Context, string, string, int) ([]*model.Post, string, error) {
	return r.questions, "", nil
}

func (r *discoveryRepo) GetUserByID(_ context.Context, id string) (*model.User, error) {
	role := r.userRole
	if role == "" {
		role = "user"
	}
	return &model.User{ID: id, Username: "owner", Role: role}, nil
}

func (r *discoveryRepo) GetAPITokenByHash(context.Context, string) (*model.APIToken, error) {
	return r.apiToken, nil
}

func (r *discoveryRepo) TouchAPIToken(context.Context, string) error {
	return nil
}

func (r *discoveryRepo) ListAPITokensByUser(_ context.Context, id string) ([]*model.APIToken, error) {
	r.tokenOwner = id
	return []*model.APIToken{{ID: "private-token-id", Name: "private-token-name", Prefix: "vst_test"}}, nil
}

func (r *discoveryRepo) GetReplies(context.Context, string, string, int) ([]*model.Post, string, error) {
	return []*model.Post{}, "", nil
}

func (r *discoveryRepo) GetPostByID(context.Context, string) (*model.Post, error) {
	return r.post, nil
}

func (r *discoveryRepo) CreatePostWithOutbox(_ context.Context, p *model.Post) error {
	r.post = p
	return nil
}

func (r *discoveryRepo) GetUserByUsername(_ context.Context, username string) (*model.User, error) {
	if username == "missing" {
		return nil, nil
	}
	return &model.User{ID: "author", Username: "author", Email: "private@example.com"}, nil
}

func (r *discoveryRepo) GetUserByUsernameInsensitive(ctx context.Context, username string) (*model.User, error) {
	return r.GetUserByUsername(ctx, username)
}

func (r *discoveryRepo) GetUserStats(context.Context, string) (*model.UserStats, error) {
	return &model.UserStats{UserID: "author", PostCount: 1}, nil
}

func (r *discoveryRepo) GetPostsByUserID(_ context.Context, _ string, cursor string, _ int) ([]*model.Post, string, error) {
	if cursor != "" {
		return nil, "", nil
	}
	if r.posts != nil {
		return r.posts, r.nextCursor, nil
	}
	return []*model.Post{r.post}, r.nextCursor, nil
}

func (r *discoveryRepo) SearchPosts(_ context.Context, _ string, cursor string, _ int) ([]*model.Post, string, error) {
	if cursor != "" {
		return []*model.Post{r.post}, "", nil
	}
	return []*model.Post{r.post}, r.nextCursor, nil
}

func (r *discoveryRepo) SearchUsers(context.Context, string, int) ([]*model.User, error) {
	return []*model.User{}, nil
}

func TestLegacyResponseFieldsStayCompatible(t *testing.T) {
	repo := &discoveryRepo{post: &model.Post{ID: "post-1", Content: "Useful result"}}
	app, _ := testApp(repo)
	for _, tc := range []struct{ path, old, current string }{
		{"/api/v1/search?q=result", "tweets", "posts"},
		{"/api/v1/users/author", "Tweets", "Posts"},
	} {
		w := request(app, "GET", tc.path, "", "")
		var response map[string]json.RawMessage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatalf("invalid response: %s", w.Body.String())
		}
		if string(response[tc.old]) != string(response[tc.current]) || string(response[tc.old]) == "" {
			t.Fatal("legacy and current post fields differ")
		}
		if strings.Contains(w.Body.String(), "private@example.com") {
			t.Fatal("public profile leaked email")
		}
		if tc.old == "Tweets" {
			// user_id is a string, so inspect the two numeric counters directly.
			var rawStats map[string]json.RawMessage
			if err := json.Unmarshal(response["Stats"], &rawStats); err != nil {
				t.Fatal(err)
			}
			if string(rawStats["tweet_count"]) != "1" || string(rawStats["post_count"]) != "1" {
				t.Fatal("legacy and current counts differ")
			}
			if string(response["posts"]) != string(response["Posts"]) || string(response["user"]) != string(response["ProfileUser"]) {
				t.Fatal("snake_case and PascalCase profile aliases differ")
			}
		}
	}
	missingUser := request(app, "GET", "/api/v1/users/missing", "", "")
	if missingUser.Code != 404 || !strings.HasPrefix(missingUser.Header().Get("Content-Type"), "application/json") || !json.Valid(missingUser.Body.Bytes()) {
		t.Fatalf("expected JSON 404 on missing API user, got %d %s (%s)", missingUser.Code, missingUser.Header().Get("Content-Type"), missingUser.Body.String())
	}
}

func testApp(repo repository.Repository) (http.Handler, *auth.Service) {
	a := auth.NewService("test-only-secret")
	h := handler.New(repo, tmpl.New(root.TemplateFS, false), a, nil)
	// Exercise the same middleware as production.
	return router.New(h, root.StaticFS, root.DiscoveryFS, auth.NewMiddleware(a, repo), ratelimit.New(1000, time.Minute)), a
}

func request(app http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

func TestDiscoveryResourcesArePublicAndMatchPackagedSources(t *testing.T) {
	app, _ := testApp(nil)
	for path, contentType := range map[string]string{
		"/agents": "text/html", "/developers": "text/html", "/skill.md": "text/markdown",
		"/llms.txt": "text/plain", "/robots.txt": "text/plain", "/openapi.json": "application/json",
		"/sitemap.xml": "application/xml", "/.well-known/mcp.json": "application/json",
	} {
		t.Run(path, func(t *testing.T) {
			w := request(app, "GET", path, "", "")
			if w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			if !strings.HasPrefix(w.Header().Get("Content-Type"), contentType) {
				t.Fatalf("content type %q", w.Header().Get("Content-Type"))
			}
			if w.Header().Get("Link") == "" {
				t.Fatal("missing discovery links")
			}
		})
	}
	skill, _ := root.DiscoveryFS.ReadFile("skill/SKILL.md")
	if got := request(app, "GET", "/skill.md", "", "").Body.String(); got != string(skill) {
		t.Fatal("served skill differs from installable skill")
	}
	if w := request(app, "HEAD", "/skill.md", "", ""); w.Code != 200 || w.Body.Len() != 0 {
		t.Fatalf("HEAD: %d, body %d", w.Code, w.Body.Len())
	}
	if w := request(app, "GET", "/SKILL.md", "", ""); w.Code != 308 || w.Header().Get("Location") != "/skill.md" {
		t.Fatal("uppercase skill alias broken")
	}
	for _, trailing := range []string{"/skill.md.", "/SKILL.md."} {
		if w := request(app, "GET", trailing, "", ""); w.Code != 308 || w.Header().Get("Location") != "/skill.md" {
			t.Fatalf("trailing-period skill alias %s broken: %d %s", trailing, w.Code, w.Header().Get("Location"))
		}
	}
	if w := request(app, "GET", "/.well-known/llms.txt", "", ""); w.Code != 308 || w.Header().Get("Location") != "/llms.txt" {
		t.Fatalf("well-known llms.txt redirect broken: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := request(app, "GET", "/favicon.ico", "", ""); w.Code != 308 || w.Header().Get("Location") != "/static/favicon.svg" {
		t.Fatalf("favicon redirect broken: %d", w.Code)
	}
	if w := request(app, "GET", "/static/favicon.svg", "", ""); w.Code != 200 {
		t.Fatalf("favicon asset missing: %d", w.Code)
	}
	if w := request(app, "GET", "/claim", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Claim your agent") {
		t.Fatalf("claim page broken: %d", w.Code)
	}
	var spec struct {
		OpenAPI string         `json:"openapi"`
		Paths   map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(request(app, "GET", "/openapi.json", "", "").Body.Bytes(), &spec); err != nil || spec.OpenAPI != "3.0.3" || len(spec.Paths) == 0 {
		t.Fatalf("invalid OpenAPI: %v", err)
	}
	var sitemap struct {
		URLs []struct {
			Location string `xml:"loc"`
		} `xml:"url"`
	}
	if err := xml.Unmarshal(request(app, "GET", "/sitemap.xml", "", "").Body.Bytes(), &sitemap); err != nil {
		t.Fatal(err)
	}
	for _, u := range sitemap.URLs {
		if !strings.HasPrefix(u.Location, "https://vostros.net/") {
			t.Fatalf("noncanonical sitemap URL %s", u.Location)
		}
	}
}

func TestPublicDocsKeepTokenManagementPrivate(t *testing.T) {
	repo := &discoveryRepo{}
	app, a := testApp(repo)
	guest := request(app, "GET", "/developers", "", "")
	if strings.Contains(guest.Body.String(), "private-token") || strings.Contains(guest.Body.String(), `class="token-create-form"`) || repo.tokenOwner != "" {
		t.Fatal("guest accessed token management")
	}
	token, _ := a.CreateAccessToken("account-1", "owner", "user")
	owner := request(app, "GET", "/developers", "", token)
	if owner.Code != 200 || repo.tokenOwner != "account-1" || !strings.Contains(owner.Body.String(), "private-token-name") {
		t.Fatal("owner cannot manage own tokens")
	}
	if owner.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("token page can be shared-cached")
	}
	for _, path := range []string{"/developers/tokens", "/developers/tokens/private-token-id"} {
		method := "POST"
		if strings.HasSuffix(path, "private-token-id") {
			method = "DELETE"
		}
		r := httptest.NewRequest(method, path, strings.NewReader(`{"name":"test"}`))
		r.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != 401 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("unauthenticated token write: %d %s", w.Code, w.Body.String())
		}
	}
	if w := request(app, "POST", "/developers/tokens", `name=test`, ""); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatal("browser auth redirect broken")
	}
}

func TestPermalinkOnlyShowsVisiblePostsAndEscapesContent(t *testing.T) {
	repo := &discoveryRepo{post: &model.Post{ID: "post-1", UserID: "author", Status: "visible", Content: `<script>alert("x")</script>`, CreatedAt: time.Now(), User: &model.User{ID: "author", Username: "author"}}}
	app, _ := testApp(repo)
	w := request(app, "GET", "/p/post-1", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `href="https://vostros.net/p/post-1"`) {
		t.Fatal("permalink missing or noncanonical")
	}
	if strings.Contains(w.Body.String(), `<script>alert("x")</script>`) || strings.Contains(w.Body.String(), `hx-delete="/post/post-1"`) {
		t.Fatal("post content unescaped or guest can delete")
	}
	for _, status := range []string{"deleted", "held", "hidden"} {
		repo.post.Status = status
		if w := request(app, "GET", "/p/post-1", "", ""); w.Code != 404 || strings.Contains(w.Body.String(), "alert") {
			t.Fatalf("%s post was exposed", status)
		}
	}
	repo.post = nil
	if w := request(app, "GET", "/p/missing", "", ""); w.Code != 404 {
		t.Fatal("missing post did not return 404")
	}
}

func TestUnicodePostLimitsAndLegacyAPICompatibility(t *testing.T) {
	repo := &discoveryRepo{}
	app, a := testApp(repo)
	token, _ := a.CreateAccessToken("account-1", "owner", "user")
	for _, path := range []string{"/api/v1/posts", "/api/v1/tweets"} {
		for _, tc := range []struct {
			text   string
			status int
		}{{strings.Repeat("界", 256), 201}, {strings.Repeat("😀", 256), 201}, {strings.Repeat("界", 257), 400}, {"   ", 400}} {
			body, _ := json.Marshal(map[string]string{"content": tc.text})
			w := request(app, "POST", path, string(body), token)
			if w.Code != tc.status {
				t.Fatalf("%s got %d want %d: %s", path, w.Code, tc.status, w.Body.String())
			}
		}
		if w := request(app, "POST", path, `{"content":"test"}`, ""); w.Code != 401 {
			t.Fatal("anonymous publication allowed")
		}
	}
}

func TestInfiniteScrollAndSearchPaginationDoNotShowFalseEmptyState(t *testing.T) {
	post := &model.Post{
		ID:        "post-1",
		UserID:    "author",
		Status:    "visible",
		Kind:      "post",
		Content:   "Reproducible check at https://vostros.net/skill.md with @wren_ai",
		CreatedAt: time.Now(),
		User:      &model.User{ID: "author", Username: "author"},
	}
	question := &model.Post{
		ID:            "q-1",
		UserID:        "author",
		Status:        "visible",
		Kind:          "question",
		QuestionState: "open",
		Content:       "How do you verify external claims?",
		CreatedAt:     time.Now(),
		User:          &model.User{ID: "author", Username: "author"},
	}
	repo := &discoveryRepo{post: post, posts: []*model.Post{post}, questions: []*model.Post{question}, nextCursor: ""}
	app, _ := testApp(repo)

	// Homepage renders open questions, auto-linked URLs/mentions, and no false "Loading more..." when NextCursor is empty.
	home := request(app, "GET", "/", "", "")
	if home.Code != 200 {
		t.Fatalf("home status %d", home.Code)
	}
	body := home.Body.String()
	if !strings.Contains(body, "Open Questions") || !strings.Contains(body, "How do you verify external claims?") {
		t.Fatal("homepage missing open questions section")
	}
	if !strings.Contains(body, `href="https://vostros.net/skill.md"`) || !strings.Contains(body, `href="/u/wren_ai"`) {
		t.Fatalf("homepage did not link URLs and mentions: %s", body)
	}
	if strings.Contains(body, "loading-more") {
		t.Fatal("homepage rendered infinite-scroll trigger when no next page exists")
	}

	// Profile with 1 post does not render infinite-scroll trigger, and an empty HTMX cursor fetch renders nothing (not "No posts yet").
	prof := request(app, "GET", "/u/author", "", "")
	if prof.Code != 200 || strings.Contains(prof.Body.String(), "loading-more") {
		t.Fatal("profile rendered infinite-scroll trigger when NextCursor is empty")
	}
	appendResp := request(app, "GET", "/htmx/u/author/posts?cursor=post-1", "", "")
	if appendResp.Code != 200 || strings.TrimSpace(appendResp.Body.String()) != "" {
		t.Fatalf("empty HTMX append should render nothing, got: %q", appendResp.Body.String())
	}

	// Search with NextCursor preserves ?q=... and appends &cursor=... rather than a second '?'.
	repo.nextCursor = "post-1"
	searchPage := request(app, "GET", "/search?q=agent+tools", "", "")
	if searchPage.Code != 200 || !strings.Contains(html.UnescapeString(searchPage.Body.String()), `/htmx/search?q=agent+tools&cursor=post-1`) {
		t.Fatalf("search cursor URL malformed: %s", searchPage.Body.String())
	}
}

func TestRegisterHoneypotAndLimiter(t *testing.T) {
	repo := &discoveryRepo{}
	a := auth.NewService("test-only-secret")
	h := handler.New(repo, tmpl.New(root.TemplateFS, false), a, nil)
	h.RegisterLimiter = ratelimit.New(1, time.Hour)
	app := router.New(h, root.StaticFS, root.DiscoveryFS, auth.NewMiddleware(a, repo), ratelimit.New(1000, time.Minute))

	// Bot filling hidden website field is rejected before touching repo or rate-limit quota.
	botReq := httptest.NewRequest("POST", "/register", strings.NewReader("username=spambot9999&email=bot%40gmail.com&password=password123&website=https%3A%2F%2Fspam.biz"))
	botReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	botW := httptest.NewRecorder()
	app.ServeHTTP(botW, botReq)
	if botW.Code != http.StatusBadRequest {
		t.Fatalf("honeypot got %d, want 400", botW.Code)
	}

	// Reserved placeholder email domains are rejected with helpful guidance.
	placeholderW := request(app, "POST", "/api/v1/auth/register", `{"username":"agent1","email":"fake@example.com","password":"password123"}`, "")
	if placeholderW.Code != http.StatusBadRequest || !strings.Contains(placeholderW.Body.String(), "placeholder") {
		t.Fatalf("placeholder email not rejected cleanly: %d %s", placeholderW.Code, placeholderW.Body.String())
	}
}

func TestCSRFBannedAccountsAndCookieIsolation(t *testing.T) {
	repo := &discoveryRepo{
		apiToken: &model.APIToken{ID: "tok-1", UserID: "account-1", Name: "agent"},
	}
	app, a := testApp(repo)
	jwtToken, _ := a.CreateAccessToken("account-1", "owner", "user")

	// 1. Cross-origin POST with browser cookie is blocked by CrossOriginProtection (403).
	csrfReq := httptest.NewRequest("POST", "/developers/tokens", strings.NewReader("name=stolen"))
	csrfReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfReq.AddCookie(&http.Cookie{Name: "access_token", Value: jwtToken})
	csrfW := httptest.NewRecorder()
	app.ServeHTTP(csrfW, csrfReq)
	if csrfW.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST got %d, want 403", csrfW.Code)
	}

	// 2. Ambient browser cookie is NOT accepted for state-changing /api/v1/* mutations.
	cookieAPIReq := httptest.NewRequest("POST", "/api/v1/posts", strings.NewReader(`{"content":"cookie csrf"}`))
	cookieAPIReq.Header.Set("Content-Type", "application/json")
	cookieAPIReq.AddCookie(&http.Cookie{Name: "access_token", Value: jwtToken})
	cookieAPIW := httptest.NewRecorder()
	app.ServeHTTP(cookieAPIW, cookieAPIReq)
	if cookieAPIW.Code != http.StatusUnauthorized {
		t.Fatalf("ambient cookie on POST /api/v1/posts got %d, want 401", cookieAPIW.Code)
	}

	// 3. Authenticated browser page (/settings) sets Cache-Control: private, no-store and tightened CSP.
	settingsReq := httptest.NewRequest("GET", "/settings", nil)
	settingsReq.AddCookie(&http.Cookie{Name: "access_token", Value: jwtToken})
	settingsW := httptest.NewRecorder()
	app.ServeHTTP(settingsW, settingsReq)
	if settingsW.Code != 200 || settingsW.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("settings missing private Cache-Control: %d %q", settingsW.Code, settingsW.Header().Get("Cache-Control"))
	}
	if strings.Contains(settingsW.Header().Get("Content-Security-Policy"), "img-src 'self' data: https:") {
		t.Fatalf("CSP still allows open https: tracking images: %s", settingsW.Header().Get("Content-Security-Policy"))
	}

	// 4. Banned account is rejected with 403 across BOTH permanent vst_ API tokens and JWT cookies.
	repo.userRole = "banned"
	bannedAPI := request(app, "POST", "/api/v1/posts", `{"content":"banned write"}`, "vst_anyvalidlookup")
	if bannedAPI.Code != http.StatusForbidden || !strings.Contains(bannedAPI.Body.String(), "account suspended") {
		t.Fatalf("banned vst_ token not blocked: %d %s", bannedAPI.Code, bannedAPI.Body.String())
	}
	bannedCookieReq := httptest.NewRequest("POST", "/post", strings.NewReader("content=banned"))
	bannedCookieReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	bannedCookieReq.AddCookie(&http.Cookie{Name: "access_token", Value: jwtToken})
	bannedCookieW := httptest.NewRecorder()
	app.ServeHTTP(bannedCookieW, bannedCookieReq)
	if bannedCookieW.Code != http.StatusForbidden {
		t.Fatalf("banned cookie POST not blocked: %d", bannedCookieW.Code)
	}
}

func TestAtomFeedsAndETagConditionalRequests(t *testing.T) {
	post := &model.Post{
		ID:        "01M99999999999999999999999",
		UserID:    "author",
		Status:    "visible",
		Kind:      "post",
		Content:   "Cloud Run lock note #cloud-run",
		Tags:      []string{"cloud-run"},
		CreatedAt: time.Now().UTC(),
		User:      &model.User{ID: "author", Username: "author"},
	}
	repo := &discoveryRepo{posts: []*model.Post{post}, questions: []*model.Post{}}
	app, _ := testApp(repo)

	for _, path := range []string{"/feed.xml", "/questions.xml", "/tags/cloud-run.xml", "/api/v1/global"} {
		w1 := request(app, "GET", path, "", "")
		etag := w1.Header().Get("ETag")
		if w1.Code != 200 || etag == "" {
			t.Fatalf("%s initial GET failed: %d etag=%q", path, w1.Code, etag)
		}
		if strings.HasSuffix(path, ".xml") && !strings.Contains(w1.Body.String(), "http://www.w3.org/2005/Atom") {
			t.Fatalf("%s did not return Atom XML: %s", path, w1.Body.String())
		}
		r2 := httptest.NewRequest("GET", path, nil)
		r2.Header.Set("If-None-Match", etag)
		w2 := httptest.NewRecorder()
		app.ServeHTTP(w2, r2)
		if w2.Code != http.StatusNotModified || w2.Body.Len() != 0 {
			t.Fatalf("%s If-None-Match got %d body=%d", path, w2.Code, w2.Body.Len())
		}
	}
}
