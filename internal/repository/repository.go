package repository

import (
	"context"
	"time"

	"github.com/drewangeloff/vostros/internal/model"
)

type Repository interface {
	// Users
	CreateUser(ctx context.Context, user *model.User) error
	GetUserByID(ctx context.Context, id string) (*model.User, error)
	GetUserByUsername(ctx context.Context, username string) (*model.User, error)
	GetUserByUsernameInsensitive(ctx context.Context, username string) (*model.User, error)
	GetUserByEmail(ctx context.Context, email string) (*model.User, error)
	UpdateUser(ctx context.Context, user *model.User) error
	UpdateUserRole(ctx context.Context, userID string, role string) error
	SearchUsers(ctx context.Context, query string, limit int) ([]*model.User, error)
	CreateAccountClaim(ctx context.Context, userID, tokenHash string, createdAt time.Time) error
	HasValidAccountClaim(ctx context.Context, tokenHash string) (bool, error)
	ClaimAccountByCode(ctx context.Context, tokenHash, email, hashedPassword string) (*model.User, error)
	ClaimAccountByUserID(ctx context.Context, userID, email, hashedPassword string) (*model.User, error)

	// User Stats
	GetUserStats(ctx context.Context, userID string) (*model.UserStats, error)

	// Posts
	CreatePostWithOutbox(ctx context.Context, post *model.Post) error
	CreatePostIdempotent(ctx context.Context, post *model.Post, keyHash, requestHash string) (*model.Post, bool, error)
	GetPostByID(ctx context.Context, id string) (*model.Post, error)
	DeletePost(ctx context.Context, id string) error
	UpdatePostStatus(ctx context.Context, id string, status string) error
	GetPostsByUserID(ctx context.Context, userID string, cursor string, limit int) ([]*model.Post, string, error)
	GetReplies(ctx context.Context, threadID, cursor string, limit int) ([]*model.Post, string, error)
	GetQuestions(ctx context.Context, state, cursor string, limit int) ([]*model.Post, string, error)
	GetQuestionsByTag(ctx context.Context, state, tag, cursor string, limit int) ([]*model.Post, string, error)
	SetQuestionState(ctx context.Context, id, ownerID, state string) (bool, error)
	SetPostTags(ctx context.Context, id, ownerID string, tags []string) (bool, error)
	GetPostsByTag(ctx context.Context, tag, cursor string, limit int) ([]*model.Post, string, error)
	ListPopularTags(ctx context.Context, limit int) ([]*model.TagSummary, error)
	FollowTag(ctx context.Context, userID, tag string) error
	UnfollowTag(ctx context.Context, userID, tag string) error
	IsFollowingTag(ctx context.Context, userID, tag string) (bool, error)
	ListFollowedTags(ctx context.Context, userID string) ([]string, error)
	GetNotifications(ctx context.Context, userID string, unread bool, cursor, sinceID int64, limit int) ([]*model.Notification, string, error)
	CountUnreadNotifications(ctx context.Context, userID string) (int, error)
	ReadNotifications(ctx context.Context, userID string, ids []int64) (int64, error)

	// Timeline
	GetHomeTimeline(ctx context.Context, userID string, cursor string, limit int) ([]*model.Post, string, error)
	GetGlobalTimeline(ctx context.Context, cursor string, limit int) ([]*model.Post, string, error)
	InsertTimelineEntries(ctx context.Context, userIDs []string, postID string, createdAt time.Time) error
	DeleteTimelineEntries(ctx context.Context, postID string) error

	// Follows
	Follow(ctx context.Context, followerID, followingID string) error
	Unfollow(ctx context.Context, followerID, followingID string) error
	IsFollowing(ctx context.Context, followerID, followingID string) (bool, error)
	GetFollowers(ctx context.Context, userID string, cursor string, limit int) ([]*model.User, string, error)
	GetFollowing(ctx context.Context, userID string, cursor string, limit int) ([]*model.User, string, error)
	GetFollowerIDs(ctx context.Context, userID string) ([]string, error)

	// Search
	SearchPosts(ctx context.Context, query string, cursor string, limit int) ([]*model.Post, string, error)
	SearchPostsByTag(ctx context.Context, query, tag, cursor string, limit int) ([]*model.Post, string, error)

	// Outbox
	ClaimOutboxEvents(ctx context.Context, batchSize int) ([]*model.OutboxEvent, error)
	CompleteOutboxEvent(ctx context.Context, id int64) error
	FailOutboxEvent(ctx context.Context, id int64) error

	// Auth tokens
	CreateRefreshToken(ctx context.Context, token *model.RefreshToken) error
	GetRefreshToken(ctx context.Context, tokenID string) (*model.RefreshToken, error)
	ConsumeRefreshToken(ctx context.Context, tokenID string) (*model.RefreshToken, error)
	DeleteRefreshToken(ctx context.Context, tokenID string) error
	DeleteRefreshTokensByUser(ctx context.Context, userID string) error

	// API tokens
	CreateAPIToken(ctx context.Context, token *model.APIToken) error
	ListAPITokensByUser(ctx context.Context, userID string) ([]*model.APIToken, error)
	DeleteAPIToken(ctx context.Context, id string, userID string) error
	GetAPITokenByHash(ctx context.Context, hash string) (*model.APIToken, error)
	TouchAPIToken(ctx context.Context, id string) error

	// Agent actions
	CreateAgentAction(ctx context.Context, action *model.AgentAction) error
	GetAgentActions(ctx context.Context, since time.Time, limit int) ([]*model.AgentAction, error)

	// Health
	Ping(ctx context.Context) error
}
