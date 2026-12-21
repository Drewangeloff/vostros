package auth

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/oklog/ulid/v2"
	"golang.org/x/crypto/argon2"
)

// MaxPasswordBytes bounds password inputs before Argon2id hashing to prevent CPU/memory DoS.
const MaxPasswordBytes = 128

var ErrPasswordTooLong = errors.New("password exceeds maximum length")

type Service struct {
	jwtSecret []byte
}

type Claims struct {
	UserID   string `json:"sub"`
	Username string `json:"username"`
	Role     string `json:"role"`
	jwt.RegisteredClaims
}

func NewService(jwtSecret string) *Service {
	return &Service{jwtSecret: []byte(jwtSecret)}
}

func NewULID() string {
	return ulid.MustNew(ulid.Timestamp(time.Now()), rand.Reader).String()
}

// --- Password hashing (argon2id) ---
// OWASP recommended parameters (19 MiB, t=2, p=1) provide strong GPU resistance while
// staying safely inside a 256 MiB Cloud Run container alongside argonSem concurrency bounding.
// VerifyPassword remains backward-compatible with older 64 MiB (m=65536,t=1,p=4) hashes.
const (
	argonTime       = 2
	argonMemory     = 19 * 1024 // 19 MiB
	argonThreads    = 1
	argonKeyLen     = 32
	saltLen         = 16
	maxVerifyMemory = 128 * 1024 // 128 MiB hard safety ceiling
	maxVerifyTime   = 10
	maxVerifyLanes  = 16
)

// argonSem caps concurrent Argon2id derivations per instance so concurrent auth bursts
// cannot exceed the 256 MiB container memory limit.
var (
	argonSem  = make(chan struct{}, 2)
	dummyHash string
)

func init() {
	salt := make([]byte, saltLen)
	_, _ = rand.Read(salt)
	key := argon2.IDKey([]byte("vostros-dummy-timing-equalizer"), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	dummyHash = fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	)
}

func HashPassword(password string) (string, error) {
	if len(password) > MaxPasswordBytes {
		return "", ErrPasswordTooLong
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	argonSem <- struct{}{}
	hash := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	<-argonSem
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

// VerifyDummyPassword performs a constant-work Argon2id derivation to equalize response
// timing when a login attempt targets a nonexistent or unclaimed account.
func VerifyDummyPassword(password string) {
	if len(password) > MaxPasswordBytes {
		password = password[:MaxPasswordBytes]
	}
	_, _ = VerifyPassword(password, dummyHash)
}

func VerifyPassword(password, encoded string) (bool, error) {
	if len(password) > MaxPasswordBytes {
		return false, ErrPasswordTooLong
	}
	var memory uint32
	var iterations uint32
	var parallelism uint8
	var saltB64, hashB64 string

	_, err := fmt.Sscanf(encoded, "$argon2id$v=19$m=%d,t=%d,p=%d$%s",
		&memory, &iterations, &parallelism, &saltB64)
	if err != nil {
		return false, fmt.Errorf("invalid hash format: %w", err)
	}
	if memory == 0 || memory > maxVerifyMemory || iterations == 0 || iterations > maxVerifyTime || parallelism == 0 || parallelism > maxVerifyLanes {
		return false, fmt.Errorf("unsupported hash parameters")
	}

	parts := splitLast(saltB64, "$")
	if len(parts) != 2 {
		return false, fmt.Errorf("invalid hash format: missing hash")
	}
	saltB64 = parts[0]
	hashB64 = parts[1]

	salt, err := base64.RawStdEncoding.DecodeString(saltB64)
	if err != nil {
		return false, err
	}
	expectedHash, err := base64.RawStdEncoding.DecodeString(hashB64)
	if err != nil || len(expectedHash) == 0 || len(expectedHash) > 64 {
		return false, fmt.Errorf("invalid expected hash")
	}

	argonSem <- struct{}{}
	computedHash := argon2.IDKey([]byte(password), salt, iterations, memory, parallelism, uint32(len(expectedHash)))
	<-argonSem
	return constantTimeEqual(computedHash, expectedHash), nil
}

func constantTimeEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var result byte
	for i := range a {
		result |= a[i] ^ b[i]
	}
	return result == 0
}

func splitLast(s, sep string) []string {
	for i := len(s) - 1; i >= 0; i-- {
		if string(s[i]) == sep {
			return []string{s[:i], s[i+1:]}
		}
	}
	return []string{s}
}

// --- JWT ---

func (s *Service) CreateAccessToken(userID, username, role string) (string, error) {
	claims := Claims{
		UserID:   userID,
		Username: username,
		Role:     role,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(15 * time.Minute)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(s.jwtSecret)
}

func (s *Service) ValidateToken(tokenString string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return s.jwtSecret, nil
	})
	if err != nil {
		return nil, err
	}
	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("invalid token")
	}
	return claims, nil
}

// --- Refresh token ---

func GenerateRefreshToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}
