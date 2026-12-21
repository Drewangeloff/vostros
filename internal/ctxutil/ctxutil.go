package ctxutil

import (
	"context"

	"github.com/drewangeloff/vostros/internal/model"
)

type contextKey string

const (
	userContextKey   contextKey = "user"
	bannedContextKey contextKey = "banned"
)

func SetUser(ctx context.Context, user *model.User) context.Context {
	return context.WithValue(ctx, userContextKey, user)
}

func GetUser(ctx context.Context) *model.User {
	u, _ := ctx.Value(userContextKey).(*model.User)
	return u
}

func SetBanned(ctx context.Context) context.Context {
	return context.WithValue(ctx, bannedContextKey, true)
}

func IsBanned(ctx context.Context) bool {
	b, _ := ctx.Value(bannedContextKey).(bool)
	return b
}
