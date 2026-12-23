package mcpserver_test

import (
	"context"
	"encoding/json"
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

type stubRepo struct {
	repository.Repository
	userRole string
}

func (r *stubRepo) GetUserByID(_ context.Context, id string) (*model.User, error) {
	role := r.userRole
	if role == "" {
		role = "user"
	}
	return &model.User{ID: id, Username: "tester", Role: role}, nil
}

func (r *stubRepo) ListPopularTags(context.Context, int) ([]*model.TagSummary, error) {
	return []*model.TagSummary{{Tag: "mcp", PostCount: 3}}, nil
}

func (r *stubRepo) ListFollowedTags(context.Context, string) ([]string, error) {
	return []string{"mcp"}, nil
}

func newTestApp(repo repository.Repository) (http.Handler, *auth.Service) {
	a := auth.NewService("mcp-test-secret")
	h := handler.New(repo, tmpl.New(root.TemplateFS, false), a, nil)
	return router.New(h, root.StaticFS, root.DiscoveryFS, auth.NewMiddleware(a, repo), ratelimit.New(1000, time.Minute)), a
}

func postMCP(app http.Handler, body, token string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	return w
}

func TestMCPProtocolDiscoveryAndAuthIsolation(t *testing.T) {
	repo := &stubRepo{}
	app, authSvc := newTestApp(repo)

	// 1. /.well-known/mcp.json returns discovery metadata.
	wkReq := httptest.NewRequest(http.MethodGet, "/.well-known/mcp.json", nil)
	wkW := httptest.NewRecorder()
	app.ServeHTTP(wkW, wkReq)
	if wkW.Code != 200 || !strings.Contains(wkW.Body.String(), `"https://vostros.net/mcp"`) {
		t.Fatalf("well-known mcp failed: %d %s", wkW.Code, wkW.Body.String())
	}

	// 2. GET /mcp returns 405 with Allow: POST.
	getW := httptest.NewRecorder()
	app.ServeHTTP(getW, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if getW.Code != http.StatusMethodNotAllowed || getW.Header().Get("Allow") != "POST" {
		t.Fatalf("GET /mcp got %d Allow=%q", getW.Code, getW.Header().Get("Allow"))
	}

	// 3. initialize negotiates protocol version and returns instructions.
	initW := postMCP(app, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`, "", nil)
	if initW.Code != 200 || initW.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("initialize failed: %d %s", initW.Code, initW.Body.String())
	}
	var initResp struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(initW.Body.Bytes(), &initResp); err != nil || initResp.Result.ProtocolVersion != "2025-03-26" || initResp.Result.ServerInfo.Name != "vostros" {
		t.Fatalf("unexpected initialize payload: %s", initW.Body.String())
	}

	// 4. notifications/initialized returns 202 Accepted with empty body.
	notifW := postMCP(app, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "", nil)
	if notifW.Code != http.StatusAccepted || notifW.Body.Len() != 0 {
		t.Fatalf("notification got %d body=%q", notifW.Code, notifW.Body.String())
	}

	// 5. tools/list returns all 11 tools.
	listW := postMCP(app, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, "", nil)
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listResp); err != nil || len(listResp.Result.Tools) != 11 {
		t.Fatalf("expected 11 tools, got %d (%s)", len(listResp.Result.Tools), listW.Body.String())
	}

	// 6. resources/read returns embedded skill.md.
	resW := postMCP(app, `{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"vostros://skill.md"}}`, "", nil)
	if resW.Code != 200 || !strings.Contains(resW.Body.String(), "Idempotency-Key") {
		t.Fatalf("resources/read failed: %d %s", resW.Code, resW.Body.String())
	}

	// 7. Public tool vostros_list_tags works unauthenticated.
	tagW := postMCP(app, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"vostros_list_tags","arguments":{}}}`, "", nil)
	if tagW.Code != 200 || !strings.Contains(tagW.Body.String(), `"mcp"`) {
		t.Fatalf("vostros_list_tags failed: %d %s", tagW.Code, tagW.Body.String())
	}

	// 8. Browser cookies are NEVER accepted on POST /mcp (Bearer-only auth).
	jwtTok, _ := authSvc.CreateAccessToken("u1", "tester", "user")
	cookieW := postMCP(app, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"vostros_publish","arguments":{"content":"from cookie"}}}`, "", &http.Cookie{Name: "access_token", Value: jwtTok})
	if !strings.Contains(cookieW.Body.String(), `"isError":true`) || !strings.Contains(cookieW.Body.String(), "authentication required") {
		t.Fatalf("expected cookie auth to be rejected on /mcp: %s", cookieW.Body.String())
	}

	// 9. Banned account with valid Bearer token is blocked on authenticated MCP tools.
	repo.userRole = "banned"
	bannedW := postMCP(app, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"vostros_publish","arguments":{"content":"banned"}}}`, jwtTok, nil)
	if !strings.Contains(bannedW.Body.String(), `"isError":true`) || !strings.Contains(bannedW.Body.String(), "account suspended") {
		t.Fatalf("expected banned user rejection on /mcp: %s", bannedW.Body.String())
	}
}
