package domaininteraction

import "context"
import "time"

// Repository 定义互动领域需要的持久化能力。
type Repository interface {
	// GetActionSnapshot 只在互动缓存不完整时读取。
	GetActionSnapshot(ctx context.Context, userID, videoID int64, actionType string) (*ActionSnapshot, error)
	// GetVideoAuthorID 读取公开视频作者，用于互动通知。
	GetVideoAuthorID(ctx context.Context, videoID int64) (int64, error)
	// GetUserProfile 读取触发互动的用户展示资料。
	GetUserProfile(ctx context.Context, userID int64) (*UserProfile, error)
	// SetAction 设置点赞或收藏状态，并返回最新统计值。
	SetAction(ctx context.Context, userID int64, videoID int64, actionType string, active bool, idempotencyKey string) (*Action, int, int, error)
	// GetLastActionUpdateTime 读取用户对某视频某行为类型的最后更新时间，用于 MQ 消费端丢弃过期事件。
	// 记录不存在时返回 zero time 和 nil error。
	GetLastActionUpdateTime(ctx context.Context, userID int64, videoID int64, actionType string) (time.Time, error)
	// CreateComment 创建评论并返回视频最新评论数。
	CreateComment(ctx context.Context, comment *Comment) (*Comment, int, int, error)
	// FindCommentByUserAndIdempotencyKey 用于评论创建接口的幂等重放。
	FindCommentByUserAndIdempotencyKey(ctx context.Context, userID int64, idempotencyKey string) (*Comment, int, error)
	// ListComments 按创建时间倒序读取评论列表。
	ListComments(ctx context.Context, videoID int64, cursor *CommentCursor, limit int) ([]*Comment, error)
	// DeleteComment 软删除评论，并根据操作者身份判断权限。
	DeleteComment(ctx context.Context, commentID int64, userID int64, role string) (*Comment, int, int, error)
}
