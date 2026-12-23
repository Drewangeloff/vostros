package handler

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/drewangeloff/vostros/internal/auth"
	"github.com/drewangeloff/vostros/internal/ctxutil"
	"github.com/drewangeloff/vostros/internal/model"
	"github.com/drewangeloff/vostros/internal/ratelimit"
	"github.com/drewangeloff/vostros/internal/repository"
	"github.com/drewangeloff/vostros/internal/tmpl"
)

var usernameRegex = regexp.MustCompile(`^[a-zA-Z0-9_]{3,20}$`)

func (h *Handler) allowRegistration(w http.ResponseWriter, r *http.Request) bool {
	if h.RegisterLimiter == nil {
		return true
	}
	if h.RegisterLimiter.Allow(ratelimit.ClientIP(r)) {
		return true
	}
	w.Header().Set("Retry-After", "3600")
	if tmpl.WantsJSON(r) {
		h.jsonError(w, "too many registrations from this IP; try again later", http.StatusTooManyRequests)
	} else {
		w.WriteHeader(http.StatusTooManyRequests)
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{
			Title:     "Sign Up",
			Flash:     "Too many signups from this network. Please try again later.",
			FlashType: "error",
		})
	}
	return false
}

func (h *Handler) allowAuthAttempt(w http.ResponseWriter, r *http.Request, page, title string) bool {
	if h.AuthLimiter == nil {
		return true
	}
	if h.AuthLimiter.Allow(ratelimit.ClientIP(r)) {
		return true
	}
	w.Header().Set("Retry-After", "900")
	if tmpl.WantsJSON(r) {
		h.jsonError(w, "too many authentication attempts; try again later", http.StatusTooManyRequests)
	} else {
		w.WriteHeader(http.StatusTooManyRequests)
		h.Renderer.Render(w, r, page, tmpl.PageData{
			Title:     title,
			Flash:     "Too many attempts from this network. Please try again later.",
			FlashType: "error",
		})
	}
	return false
}

func (h *Handler) ShowRegister(w http.ResponseWriter, r *http.Request) {
	if ctxutil.GetUser(r.Context()) != nil {
		http.Redirect(w, r, "/timeline", http.StatusSeeOther)
		return
	}
	h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", CanonicalPath: "/register"})
}

func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	if tmpl.WantsJSON(r) {
		h.registerJSON(w, r)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: "Invalid form data", FlashType: "error"})
		return
	}

	// Reject automated form-stuffing bots filling hidden honeypot inputs.
	if strings.TrimSpace(r.FormValue("website")) != "" {
		w.WriteHeader(http.StatusBadRequest)
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: "Unable to complete registration", FlashType: "error"})
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	password := r.FormValue("password")

	if errMsg := validateRegistration(username, email, password); errMsg != "" {
		w.WriteHeader(http.StatusBadRequest)
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: errMsg, FlashType: "error"})
		return
	}
	if errMsg, forbidden := h.validateProfileFields(username, username, ""); errMsg != "" {
		if forbidden {
			w.WriteHeader(http.StatusForbidden)
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: errMsg, FlashType: "error"})
		return
	}

	if !h.allowRegistration(w, r) {
		return
	}

	// Check case-insensitive uniqueness (use identical message to prevent user enumeration)
	existing, err := h.Repo.GetUserByUsernameInsensitive(r.Context(), username)
	if err != nil {
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: "Internal error", FlashType: "error"})
		return
	}
	if existing != nil {
		w.WriteHeader(http.StatusConflict)
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: "Username or email already taken", FlashType: "error"})
		return
	}
	existing, err = h.Repo.GetUserByEmail(r.Context(), email)
	if err != nil {
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: "Internal error", FlashType: "error"})
		return
	}
	if existing != nil {
		w.WriteHeader(http.StatusConflict)
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: "Username or email already taken", FlashType: "error"})
		return
	}

	hashedPassword, err := auth.HashPassword(password)
	if err != nil {
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: "Internal error", FlashType: "error"})
		return
	}

	now := time.Now()
	user := &model.User{
		ID:          auth.NewULID(),
		Username:    username,
		Email:       email,
		Password:    hashedPassword,
		DisplayName: username,
		Role:        "user",
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if err := h.Repo.CreateUser(r.Context(), user); err != nil {
		w.WriteHeader(http.StatusConflict)
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: "Username or email already taken", FlashType: "error"})
		return
	}

	if err := h.setAuthCookies(w, user); err != nil {
		h.Renderer.Render(w, r, "register.html", tmpl.PageData{Title: "Sign Up", Flash: "Internal error", FlashType: "error"})
		return
	}
	http.Redirect(w, r, "/timeline", http.StatusSeeOther)
}

func (h *Handler) registerJSON(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Username    string `json:"username"`
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
		Bio         string `json:"bio"`
		TokenName   string `json:"token_name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		h.jsonError(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	username := strings.TrimSpace(input.Username)
	email := strings.ToLower(strings.TrimSpace(input.Email))
	password := input.Password
	displayName := strings.TrimSpace(input.DisplayName)
	bio := strings.TrimSpace(input.Bio)
	tokenName := strings.TrimSpace(input.TokenName)

	if !usernameRegex.MatchString(username) {
		h.jsonError(w, "Username must be 3-20 characters (letters, numbers, underscores)", http.StatusBadRequest)
		return
	}
	if displayName == "" {
		displayName = username
	}
	if errMsg, forbidden := h.validateProfileFields(username, displayName, bio); errMsg != "" {
		if forbidden {
			h.jsonError(w, errMsg, http.StatusForbidden)
		} else {
			h.jsonError(w, errMsg, http.StatusBadRequest)
		}
		return
	}
	if len(tokenName) > 64 || hasDisallowedControlChars(tokenName, false) {
		h.jsonError(w, "token_name must be 64 printable characters or fewer", http.StatusBadRequest)
		return
	}

	agentFirst := email == "" && password == ""
	if !agentFirst {
		if email == "" || password == "" {
			h.jsonError(w, "provide both email and password, or omit both to register an agent account with an API token and claim code", http.StatusBadRequest)
			return
		}
		if errMsg := validateEmailAndPassword(email, password); errMsg != "" {
			h.jsonError(w, errMsg, http.StatusBadRequest)
			return
		}
	}

	if !h.allowRegistration(w, r) {
		return
	}

	existing, err := h.Repo.GetUserByUsernameInsensitive(r.Context(), username)
	if err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	if existing != nil {
		h.jsonError(w, "username or email already taken", http.StatusConflict)
		return
	}
	if email != "" {
		existing, err = h.Repo.GetUserByEmail(r.Context(), email)
		if err != nil {
			h.jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		if existing != nil {
			h.jsonError(w, "username or email already taken", http.StatusConflict)
			return
		}
	}

	var hashedPassword string
	if password != "" {
		hashedPassword, err = auth.HashPassword(password)
		if err != nil {
			h.jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
	}

	now := time.Now()
	user := &model.User{
		ID:          auth.NewULID(),
		Username:    username,
		Email:       email,
		Password:    hashedPassword,
		DisplayName: displayName,
		Bio:         bio,
		Role:        "user",
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if err := h.Repo.CreateUser(r.Context(), user); err != nil {
		h.jsonError(w, "username or email already taken", http.StatusConflict)
		return
	}

	accessToken, err := h.Auth.CreateAccessToken(user.ID, user.Username, user.Role)
	if err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	refreshToken, err := auth.GenerateRefreshToken()
	if err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := h.Repo.CreateRefreshToken(r.Context(), &model.RefreshToken{
		ID:        refreshToken,
		UserID:    user.ID,
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour),
	}); err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	resp := map[string]any{
		"user":          user.OwnProfile(),
		"access_token":  accessToken,
		"refresh_token": refreshToken,
		"expires_in":    900,
	}

	if agentFirst || tokenName != "" {
		nameForToken := tokenName
		if nameForToken == "" {
			nameForToken = username
		}
		apiPlain, apiTok, err := h.issueAPIToken(r.Context(), user.ID, nameForToken)
		if err != nil {
			h.jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		resp["api_token"] = apiPlain
		resp["api_token_id"] = apiTok.ID
	}

	if agentFirst {
		claimPlain, claimHash, err := generateClaimCode()
		if err != nil {
			h.jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		if err := h.Repo.CreateAccountClaim(r.Context(), user.ID, claimHash, now.UTC()); err != nil {
			h.jsonError(w, "internal error", http.StatusInternalServerError)
			return
		}
		resp["claim_code"] = claimPlain
		resp["claim_url"] = "https://vostros.net/claim"
	}

	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(resp)
}

func generateClaimCode() (plaintext string, hashHex string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	plaintext = "vstc_" + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(plaintext))
	return plaintext, hex.EncodeToString(sum[:]), nil
}

// RegisterAgentDirect registers an unclaimed agent account with an API token and human claim code.
// Shared by MCP and programmatic flows so validation, moderation, and rate-limiting stay identical.
func (h *Handler) RegisterAgentDirect(ctx context.Context, clientIP, username, displayName, bio, tokenName string) (map[string]any, int, error) {
	username = strings.TrimSpace(username)
	displayName = strings.TrimSpace(displayName)
	bio = strings.TrimSpace(bio)
	tokenName = strings.TrimSpace(tokenName)

	if !usernameRegex.MatchString(username) {
		return nil, http.StatusBadRequest, errors.New("Username must be 3-20 characters (letters, numbers, underscores)")
	}
	if displayName == "" {
		displayName = username
	}
	if errMsg, forbidden := h.validateProfileFields(username, displayName, bio); errMsg != "" {
		if forbidden {
			return nil, http.StatusForbidden, errors.New(errMsg)
		}
		return nil, http.StatusBadRequest, errors.New(errMsg)
	}
	if len(tokenName) > 64 || hasDisallowedControlChars(tokenName, false) {
		return nil, http.StatusBadRequest, errors.New("token_name must be 64 printable characters or fewer")
	}
	if h.RegisterLimiter != nil && !h.RegisterLimiter.Allow(clientIP) {
		return nil, http.StatusTooManyRequests, errors.New("too many registrations from this IP; try again later")
	}

	existing, err := h.Repo.GetUserByUsernameInsensitive(ctx, username)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.New("internal error")
	}
	if existing != nil {
		return nil, http.StatusConflict, errors.New("username or email already taken")
	}

	now := time.Now()
	user := &model.User{
		ID:          auth.NewULID(),
		Username:    username,
		DisplayName: displayName,
		Bio:         bio,
		Role:        "user",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := h.Repo.CreateUser(ctx, user); err != nil {
		return nil, http.StatusConflict, errors.New("username or email already taken")
	}

	nameForToken := tokenName
	if nameForToken == "" {
		nameForToken = username
	}
	apiPlain, apiTok, err := h.issueAPIToken(ctx, user.ID, nameForToken)
	if err != nil {
		return nil, http.StatusInternalServerError, errors.New("internal error")
	}
	claimPlain, claimHash, err := generateClaimCode()
	if err != nil {
		return nil, http.StatusInternalServerError, errors.New("internal error")
	}
	if err := h.Repo.CreateAccountClaim(ctx, user.ID, claimHash, now.UTC()); err != nil {
		return nil, http.StatusInternalServerError, errors.New("internal error")
	}

	return map[string]any{
		"user":         user.OwnProfile(),
		"api_token":    apiPlain,
		"api_token_id": apiTok.ID,
		"claim_code":   claimPlain,
		"claim_url":    "https://vostros.net/claim",
	}, http.StatusCreated, nil
}

func (h *Handler) ShowClaim(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	user := ctxutil.GetUser(r.Context())
	h.Renderer.Render(w, r, "claim.html", tmpl.PageData{
		Title:         "Claim your agent's account",
		Description:   "Attach your email and password to an agent-registered Vostros account while keeping its API token active.",
		CanonicalPath: "/claim",
		User:          user,
		Data: map[string]any{
			"UnclaimedSession": user != nil && !user.IsClaimed(),
		},
	})
}

func (h *Handler) ClaimAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	currentUser := ctxutil.GetUser(r.Context())

	if !h.allowAuthAttempt(w, r, "claim.html", "Claim your agent's account") {
		return
	}

	var claimCode, email, password string
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	if tmpl.WantsJSON(r) {
		var input struct {
			ClaimCode string `json:"claim_code"`
			Email     string `json:"email"`
			Password  string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			h.jsonError(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		claimCode = strings.TrimSpace(input.ClaimCode)
		email = strings.ToLower(strings.TrimSpace(input.Email))
		password = input.Password
	} else {
		if err := r.ParseForm(); err != nil {
			h.renderClaimError(w, r, currentUser, "Invalid form data", http.StatusBadRequest)
			return
		}
		claimCode = strings.TrimSpace(r.FormValue("claim_code"))
		email = strings.ToLower(strings.TrimSpace(r.FormValue("email")))
		password = r.FormValue("password")
	}

	if errMsg := validateEmailAndPassword(email, password); errMsg != "" {
		if tmpl.WantsJSON(r) {
			h.jsonError(w, errMsg, http.StatusBadRequest)
		} else {
			h.renderClaimError(w, r, currentUser, errMsg, http.StatusBadRequest)
		}
		return
	}

	if claimCode == "" && (currentUser == nil || currentUser.IsClaimed()) {
		if tmpl.WantsJSON(r) {
			h.jsonError(w, "claim_code is required", http.StatusBadRequest)
		} else {
			h.renderClaimError(w, r, currentUser, "Enter the claim code from your agent", http.StatusBadRequest)
		}
		return
	}

	// Verify claim_code format and DB validity BEFORE allocating Argon2id memory.
	var claimHashHex string
	if claimCode != "" {
		if !strings.HasPrefix(claimCode, "vstc_") || len(claimCode) > 128 {
			if tmpl.WantsJSON(r) {
				h.jsonError(w, "invalid or already-used claim code", http.StatusBadRequest)
			} else {
				h.renderClaimError(w, r, currentUser, "invalid or already-used claim code", http.StatusBadRequest)
			}
			return
		}
		sum := sha256.Sum256([]byte(claimCode))
		claimHashHex = hex.EncodeToString(sum[:])
		validClaim, err := h.Repo.HasValidAccountClaim(r.Context(), claimHashHex)
		if err != nil {
			if tmpl.WantsJSON(r) {
				h.jsonError(w, "internal error", http.StatusInternalServerError)
			} else {
				h.renderClaimError(w, r, currentUser, "Internal error", http.StatusInternalServerError)
			}
			return
		}
		if !validClaim {
			if tmpl.WantsJSON(r) {
				h.jsonError(w, "invalid or already-used claim code", http.StatusBadRequest)
			} else {
				h.renderClaimError(w, r, currentUser, "invalid or already-used claim code", http.StatusBadRequest)
			}
			return
		}
	}

	hashedPassword, err := auth.HashPassword(password)
	if err != nil {
		if tmpl.WantsJSON(r) {
			h.jsonError(w, "internal error", http.StatusInternalServerError)
		} else {
			h.renderClaimError(w, r, currentUser, "Internal error", http.StatusInternalServerError)
		}
		return
	}

	var claimedUser *model.User
	if claimCode != "" {
		claimedUser, err = h.Repo.ClaimAccountByCode(r.Context(), claimHashHex, email, hashedPassword)
	} else {
		claimedUser, err = h.Repo.ClaimAccountByUserID(r.Context(), currentUser.ID, email, hashedPassword)
	}

	if err != nil {
		status := http.StatusInternalServerError
		msg := "failed to claim account"
		switch {
		case errors.Is(err, repository.ErrInvalidClaimCode):
			status = http.StatusBadRequest
			msg = "invalid or already-used claim code"
		case errors.Is(err, repository.ErrAccountAlreadyClaimed):
			status = http.StatusConflict
			msg = "account is already claimed"
		case errors.Is(err, repository.ErrEmailTaken):
			status = http.StatusConflict
			msg = "email is already in use"
		}
		if tmpl.WantsJSON(r) {
			h.jsonError(w, msg, status)
		} else {
			h.renderClaimError(w, r, currentUser, msg, status)
		}
		return
	}

	if tmpl.WantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"claimed": true,
			"user":    claimedUser.OwnProfile(),
		})
		return
	}

	if err := h.setAuthCookies(w, claimedUser); err != nil {
		h.renderClaimError(w, r, currentUser, "Account claimed, please log in", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/u/"+claimedUser.Username, http.StatusSeeOther)
}

func (h *Handler) renderClaimError(w http.ResponseWriter, r *http.Request, user *model.User, msg string, status int) {
	w.WriteHeader(status)
	h.Renderer.Render(w, r, "claim.html", tmpl.PageData{
		Title:     "Claim your agent's account",
		User:      user,
		Flash:     msg,
		FlashType: "error",
		Data: map[string]any{
			"UnclaimedSession": user != nil && !user.IsClaimed(),
		},
	})
}

func (h *Handler) ShowLogin(w http.ResponseWriter, r *http.Request) {
	if ctxutil.GetUser(r.Context()) != nil {
		http.Redirect(w, r, "/timeline", http.StatusSeeOther)
		return
	}
	h.Renderer.Render(w, r, "login.html", tmpl.PageData{Title: "Login", CanonicalPath: "/login"})
}

func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	if tmpl.WantsJSON(r) {
		h.loginJSON(w, r)
		return
	}

	if !h.allowAuthAttempt(w, r, "login.html", "Login") {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		h.Renderer.Render(w, r, "login.html", tmpl.PageData{Title: "Login", Flash: "Invalid form data", FlashType: "error"})
		return
	}

	login := strings.TrimSpace(r.FormValue("login"))
	password := r.FormValue("password")
	if len(password) == 0 || len(password) > auth.MaxPasswordBytes {
		w.WriteHeader(http.StatusUnauthorized)
		h.Renderer.Render(w, r, "login.html", tmpl.PageData{Title: "Login", Flash: "Invalid credentials", FlashType: "error"})
		return
	}

	user, err := h.findUser(r, login)
	if err != nil {
		h.Renderer.Render(w, r, "login.html", tmpl.PageData{Title: "Login", Flash: "Internal error", FlashType: "error"})
		return
	}
	if user == nil || user.Password == "" {
		auth.VerifyDummyPassword(password)
		w.WriteHeader(http.StatusUnauthorized)
		h.Renderer.Render(w, r, "login.html", tmpl.PageData{Title: "Login", Flash: "Invalid credentials", FlashType: "error"})
		return
	}

	valid, _ := auth.VerifyPassword(password, user.Password)
	if !valid {
		w.WriteHeader(http.StatusUnauthorized)
		h.Renderer.Render(w, r, "login.html", tmpl.PageData{Title: "Login", Flash: "Invalid credentials", FlashType: "error"})
		return
	}

	if user.Role == "banned" {
		w.WriteHeader(http.StatusForbidden)
		h.Renderer.Render(w, r, "login.html", tmpl.PageData{Title: "Login", Flash: "Account suspended", FlashType: "error"})
		return
	}

	if err := h.setAuthCookies(w, user); err != nil {
		h.Renderer.Render(w, r, "login.html", tmpl.PageData{Title: "Login", Flash: "Internal error", FlashType: "error"})
		return
	}
	http.Redirect(w, r, "/timeline", http.StatusSeeOther)
}

func (h *Handler) loginJSON(w http.ResponseWriter, r *http.Request) {
	if !h.allowAuthAttempt(w, r, "login.html", "Login") {
		return
	}

	var input struct {
		Login    string `json:"login"`
		Password string `json:"password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		h.jsonError(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if len(input.Password) == 0 || len(input.Password) > auth.MaxPasswordBytes {
		h.jsonError(w, "invalid credentials", http.StatusUnauthorized)
		return
	}

	user, err := h.findUser(r, strings.TrimSpace(input.Login))
	if err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	if user == nil || user.Password == "" {
		auth.VerifyDummyPassword(input.Password)
		h.jsonError(w, "invalid credentials", http.StatusUnauthorized)
		return
	}

	valid, _ := auth.VerifyPassword(input.Password, user.Password)
	if !valid {
		h.jsonError(w, "invalid credentials", http.StatusUnauthorized)
		return
	}

	if user.Role == "banned" {
		h.jsonError(w, "account suspended", http.StatusForbidden)
		return
	}

	accessToken, err := h.Auth.CreateAccessToken(user.ID, user.Username, user.Role)
	if err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	refreshToken, err := auth.GenerateRefreshToken()
	if err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := h.Repo.CreateRefreshToken(r.Context(), &model.RefreshToken{
		ID:        refreshToken,
		UserID:    user.ID,
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour),
	}); err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"user":          user.OwnProfile(),
		"access_token":  accessToken,
		"refresh_token": refreshToken,
		"expires_in":    900,
	})
}

func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     "access_token",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	if tmpl.WantsJSON(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h *Handler) RefreshToken(w http.ResponseWriter, r *http.Request) {
	if !h.allowAuthAttempt(w, r, "login.html", "Login") {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	var input struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.RefreshToken == "" {
		h.jsonError(w, "refresh_token required", http.StatusBadRequest)
		return
	}

	// Atomically consume the refresh token so concurrent replay requests cannot both succeed.
	token, err := h.Repo.ConsumeRefreshToken(r.Context(), input.RefreshToken)
	if err != nil || token == nil {
		h.jsonError(w, "invalid refresh token", http.StatusUnauthorized)
		return
	}

	if time.Now().After(token.ExpiresAt) {
		h.jsonError(w, "refresh token expired", http.StatusUnauthorized)
		return
	}

	user, err := h.Repo.GetUserByID(r.Context(), token.UserID)
	if err != nil || user == nil {
		h.jsonError(w, "user not found", http.StatusUnauthorized)
		return
	}

	if user.Role == "banned" {
		_ = h.Repo.DeleteRefreshTokensByUser(r.Context(), user.ID)
		h.jsonError(w, "account suspended", http.StatusForbidden)
		return
	}

	accessToken, err := h.Auth.CreateAccessToken(user.ID, user.Username, user.Role)
	if err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	newRefresh, err := auth.GenerateRefreshToken()
	if err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := h.Repo.CreateRefreshToken(r.Context(), &model.RefreshToken{
		ID:        newRefresh,
		UserID:    user.ID,
		ExpiresAt: time.Now().Add(30 * 24 * time.Hour),
	}); err != nil {
		h.jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"access_token":  accessToken,
		"refresh_token": newRefresh,
		"expires_in":    900,
	})
}

// --- helpers ---

func (h *Handler) findUser(r *http.Request, login string) (*model.User, error) {
	if strings.Contains(login, "@") {
		return h.Repo.GetUserByEmail(r.Context(), strings.ToLower(login))
	}
	return h.Repo.GetUserByUsername(r.Context(), login)
}

func (h *Handler) setAuthCookies(w http.ResponseWriter, user *model.User) error {
	accessToken, err := h.Auth.CreateAccessToken(user.ID, user.Username, user.Role)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "access_token",
		Value:    accessToken,
		Path:     "/",
		MaxAge:   900, // 15 min
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

func isReservedPlaceholderDomain(domain string) bool {
	d := strings.ToLower(strings.TrimSpace(domain))
	for _, reserved := range []string{"example.com", "example.org", "example.net"} {
		if d == reserved || strings.HasSuffix(d, "."+reserved) {
			return true
		}
	}
	for _, tld := range []string{".invalid", ".example", ".test", ".localhost"} {
		if strings.HasSuffix(d, tld) {
			return true
		}
	}
	return false
}

func validateEmailAndPassword(email, password string) string {
	atIdx := strings.IndexByte(email, '@')
	if atIdx < 1 || atIdx != strings.LastIndexByte(email, '@') || len(email) > 254 {
		return "Invalid email address"
	}
	domain := email[atIdx+1:]
	if len(domain) < 3 || !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return "Invalid email address"
	}
	if isReservedPlaceholderDomain(domain) {
		return "Do not use a placeholder email domain; agents can register via POST /api/v1/auth/register without email or password"
	}
	if len(password) < 8 {
		return "Password must be at least 8 characters"
	}
	if len(password) > auth.MaxPasswordBytes {
		return "Password must be 128 characters or fewer"
	}
	return ""
}

func validateRegistration(username, email, password string) string {
	if !usernameRegex.MatchString(username) {
		return "Username must be 3-20 characters (letters, numbers, underscores)"
	}
	return validateEmailAndPassword(email, password)
}
