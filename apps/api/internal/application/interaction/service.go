package applicationinteraction

import (
	domaininteraction "GCFeed/internal/domain/interaction"
	domainmessage "GCFeed/internal/domain/message"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const defaultCommentLimit = 20
const hotScoreLikeWeight = 3
const hotScoreFavoriteWeight = 4
const hotScoreCommentWeight = 5

var ErrLoadInteractionFailed = errors.New("failed to load interaction")
var ErrSaveInteractionFailed = errors.New("failed to save interaction")
var ErrUpdateInteractionFailed = errors.New("failed to update interaction")

type Service struct {
	repo             domaininteraction.Repository
	hotScoreRecorder HotScoreRecorder
	statCache        StatCache
	actionStateStore ActionStateStore
	actionPublisher  ActionEventPublisher
	messageWriter    MessageWriter
}

// HotScoreRecorder 把互动变化投递到热榜分钟桶。
type HotScoreRecorder interface {
	AddHotScore(ctx context.Context, videoID int64, scoreDelta int, at time.Time) error
}

// StatCache 同步 Feed 展示所需的视频互动计数缓存。
type StatCache interface {
	SetCommentCount(ctx context.Context, videoID int64, count int) error
}

type Option func(*Service)

type ActionStateResult struct {
	// Version 为 0 表示无需投递，否则携带对应目标状态的业务版本。
	Version        int64
	VideoID        int64
	ActionType     string
	Active         bool
	LikeCount      int
	FavoriteCount  int
	Delta          int
	IdempotencyKey string
}

// ActionStateStore 保存点赞收藏的快速状态和计数。
type ActionStateStore interface {
	SetActionState(ctx context.Context, userID int64, videoID int64, actionType string, active bool, idempotencyKey string, snapshot *domaininteraction.ActionSnapshot) (*ActionStateResult, error)
	MarkActionPublished(ctx context.Context, event *ActionChangedEvent) error
	ActionCacheCleaner
}

// ActionCacheCleaner 只清除已结束的版本，保留同一用户更新的意图。
type ActionCacheCleaner interface {
	ClearAction(ctx context.Context, event *ActionChangedEvent) error
}

// ActionEventPublisher 投递点赞收藏变更事件。
type ActionEventPublisher interface {
	PublishActionChanged(ctx context.Context, event *ActionChangedEvent) error
}

// MessageWriter 写入互动触发的站内消息。
type MessageWriter interface {
	CreateFromEvent(ctx context.Context, userID int64, messageType string, title string, content string, eventID string, idempotencyKey string) (any, error)
}

// ActorMessageWriter 可在消息里携带触发互动的用户资料。
type ActorMessageWriter interface {
	CreateFromActorEvent(ctx context.Context, userID int64, messageType string, title string, content string, eventID string, idempotencyKey string, actorID int64, actorNickname string, actorAvatarURL string) (any, error)
}

type ActionChangedEvent struct {
	// 旧生产端已经更新热度、通知。消费积压旧消息时只落库。
	EffectsOnCommit bool      `json:"effects_on_commit,omitempty"`
	Redelivered     bool      `json:"-"`
	Version         int64     `json:"version"`
	EventID         string    `json:"event_id"`
	UserID          int64     `json:"user_id"`
	VideoID         int64     `json:"video_id"`
	ActionType      string    `json:"action_type"`
	Active          bool      `json:"active"`
	IdempotencyKey  string    `json:"idempotency_key"`
	OccurredAt      time.Time `json:"occurred_at"`
}

type ActionResult struct {
	VideoID       int64
	ActionType    string
	Active        bool
	LikeCount     int
	FavoriteCount int
}

type CreateCommentResult struct {
	Comment      *domaininteraction.Comment
	CommentCount int
}

type DeleteCommentResult struct {
	CommentID    int64
	Status       int
	CommentCount int
}

type CommentListResult struct {
	Items      []*domaininteraction.Comment
	NextCursor string
	HasMore    bool
}

type commentCursorPayload struct {
	CreatedAt string `json:"created_at"`
	CommentID int64  `json:"comment_id"`
}

func New(repo domaininteraction.Repository, options ...Option) *Service {
	service := &Service{repo: repo}
	for _, option := range options {
		option(service)
	}
	return service
}

// WithHotScoreRecorder 为互动服务启用热榜增量写入。
func WithHotScoreRecorder(recorder HotScoreRecorder) Option {
	return func(s *Service) {
		s.hotScoreRecorder = recorder
	}
}

// WithStatCache 为评论写入后的 Feed 计数展示启用缓存同步。
func WithStatCache(cache StatCache) Option {
	return func(s *Service) {
		s.statCache = cache
	}
}

// WithAsyncActionPipeline 为点赞收藏启用 Redis 快速写和 MQ 异步落库。
func WithAsyncActionPipeline(store ActionStateStore, publisher ActionEventPublisher) Option {
	return func(s *Service) {
		s.actionStateStore = store
		s.actionPublisher = publisher
	}
}

// WithMessageWriter 为点赞和评论成功后的通知写入启用消息中心。
func WithMessageWriter(writer MessageWriter) Option {
	return func(s *Service) {
		s.messageWriter = writer
	}
}

// Like 设置用户对视频的点赞状态为有效。
func (s *Service) Like(ctx context.Context, userID int64, videoID int64, idempotencyKey string) (*ActionResult, error) {
	return s.setAction(ctx, userID, videoID, domaininteraction.ActionTypeLike, true, idempotencyKey)
}

// Unlike 设置用户对视频的点赞状态为取消。
func (s *Service) Unlike(ctx context.Context, userID int64, videoID int64, idempotencyKey string) (*ActionResult, error) {
	return s.setAction(ctx, userID, videoID, domaininteraction.ActionTypeLike, false, idempotencyKey)
}

// Favorite 设置用户对视频的收藏状态为有效。
func (s *Service) Favorite(ctx context.Context, userID int64, videoID int64, idempotencyKey string) (*ActionResult, error) {
	return s.setAction(ctx, userID, videoID, domaininteraction.ActionTypeFavorite, true, idempotencyKey)
}

// Unfavorite 设置用户对视频的收藏状态为取消。
func (s *Service) Unfavorite(ctx context.Context, userID int64, videoID int64, idempotencyKey string) (*ActionResult, error) {
	return s.setAction(ctx, userID, videoID, domaininteraction.ActionTypeFavorite, false, idempotencyKey)
}

// CreateComment 创建评论，并通过幂等键防止客户端重试生成重复评论。
func (s *Service) CreateComment(ctx context.Context, userID int64, videoID int64, content string, idempotencyKey string) (*CreateCommentResult, error) {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if len(idempotencyKey) > domaininteraction.MaxIdempotencyKeyLength {
		return nil, domaininteraction.ErrIdempotencyKeyTooLong
	}

	if idempotencyKey != "" {
		// 幂等键命中时返回已创建的评论，客户端重试可以拿到同一结果。
		comment, count, err := s.repo.FindCommentByUserAndIdempotencyKey(ctx, userID, idempotencyKey)
		if err == nil {
			return &CreateCommentResult{Comment: comment, CommentCount: count}, nil
		}
		if !errors.Is(err, domaininteraction.ErrCommentNotFound) {
			return nil, ErrLoadInteractionFailed
		}
	}

	comment, err := domaininteraction.NewComment(videoID, userID, content, idempotencyKey)
	if err != nil {
		return nil, err
	}

	created, count, delta, err := s.repo.CreateComment(ctx, comment)
	if err != nil {
		if errors.Is(err, domaininteraction.ErrVideoNotFound) {
			return nil, domaininteraction.ErrVideoNotFound
		}
		return nil, ErrSaveInteractionFailed
	}
	s.recordHotScore(ctx, created.VideoID, delta*hotScoreCommentWeight)
	s.syncCommentCount(ctx, created.VideoID, count)
	if delta > 0 {
		s.notifyComment(ctx, created)
	}

	return &CreateCommentResult{Comment: created, CommentCount: count}, nil
}

// ListComments 使用游标分页查询评论，返回下一页游标和 has_more。
func (s *Service) ListComments(ctx context.Context, videoID int64, cursor string, limit int) (*CommentListResult, error) {
	if videoID <= 0 {
		return nil, domaininteraction.ErrInvalidVideoID
	}

	parsedCursor, err := parseCommentCursor(cursor)
	if err != nil {
		return nil, err
	}
	limit = normalizeCommentLimit(limit)

	// 多查 1 条用于判断是否还有下一页，返回给客户端时再裁掉。
	items, err := s.repo.ListComments(ctx, videoID, parsedCursor, limit+1)
	if err != nil {
		return nil, ErrLoadInteractionFailed
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}

	nextCursor := ""
	if len(items) > 0 {
		nextCursor = encodeCommentCursor(&domaininteraction.CommentCursor{
			CreatedAt: items[len(items)-1].CreatedAt,
			CommentID: items[len(items)-1].ID,
		})
	}

	return &CommentListResult{
		Items:      items,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

// DeleteComment 删除评论并返回删除后的评论状态和视频评论数。
func (s *Service) DeleteComment(ctx context.Context, commentID int64, userID int64, role string) (*DeleteCommentResult, error) {
	if commentID <= 0 {
		return nil, domaininteraction.ErrInvalidCommentID
	}
	if userID <= 0 {
		return nil, domaininteraction.ErrInvalidUserID
	}

	comment, count, delta, err := s.repo.DeleteComment(ctx, commentID, userID, role)
	if err != nil {
		if errors.Is(err, domaininteraction.ErrCommentNotFound) ||
			errors.Is(err, domaininteraction.ErrCommentPermissionDenied) {
			return nil, err
		}
		return nil, ErrUpdateInteractionFailed
	}
	s.recordHotScore(ctx, comment.VideoID, delta*hotScoreCommentWeight)
	s.syncCommentCount(ctx, comment.VideoID, count)

	return &DeleteCommentResult{
		CommentID:    comment.ID,
		Status:       comment.Status,
		CommentCount: count,
	}, nil
}

// setAction 统一处理点赞和收藏状态变更，actionType 区分点赞或收藏，active 表示目标状态。
func (s *Service) setAction(ctx context.Context, userID int64, videoID int64, actionType string, active bool, idempotencyKey string) (*ActionResult, error) {
	if userID <= 0 {
		return nil, domaininteraction.ErrInvalidUserID
	}
	if videoID <= 0 {
		return nil, domaininteraction.ErrInvalidVideoID
	}
	if len(strings.TrimSpace(idempotencyKey)) > domaininteraction.MaxIdempotencyKeyLength {
		return nil, domaininteraction.ErrIdempotencyKeyTooLong
	}

	actionType, err := domaininteraction.NormalizeActionType(actionType)
	if err != nil {
		return nil, err
	}
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	snapshot, err := s.repo.GetActionSnapshot(ctx, userID, videoID, actionType)
	if err != nil {
		if errors.Is(err, domaininteraction.ErrVideoNotFound) {
			return nil, domaininteraction.ErrVideoNotFound
		}
		return nil, ErrUpdateInteractionFailed
	}
	if s.actionStateStore != nil && s.actionPublisher != nil {
		state, err := s.actionStateStore.SetActionState(ctx, userID, videoID, actionType, active, idempotencyKey, snapshot)
		if err == nil {
			return s.publishAction(ctx, userID, state)
		}
	}

	// Redis 未启用或状态更新失败，仍使用同一版本规则同步写库。
	if idempotencyKey != "" && snapshot.IdempotencyKey == idempotencyKey {
		active = snapshot.Status == domaininteraction.ActionStatusActive
	}
	action, count, delta, err := s.repo.SetAction(ctx, userID, videoID, actionType, active, idempotencyKey, snapshot.NextVersion)
	if err != nil {
		return nil, actionWriteError(err)
	}
	if s.actionStateStore != nil {
		_ = s.actionStateStore.ClearAction(ctx, &ActionChangedEvent{UserID: userID, VideoID: videoID, ActionType: actionType, Version: action.Version})
	}
	result := &ActionResult{VideoID: videoID, ActionType: actionType, Active: action.Active(), LikeCount: snapshot.LikeCount, FavoriteCount: snapshot.FavoriteCount}
	if actionType == domaininteraction.ActionTypeLike {
		result.LikeCount = count
	} else {
		result.FavoriteCount = count
	}
	if err := s.recordActionChange(ctx, action, delta, time.Now()); err != nil {
		log.Printf("record like notification failed: %v", err)
	}
	return result, nil
}

func (s *Service) publishAction(ctx context.Context, userID int64, state *ActionStateResult) (*ActionResult, error) {
	result := &ActionResult{VideoID: state.VideoID, ActionType: state.ActionType, Active: state.Active, LikeCount: state.LikeCount, FavoriteCount: state.FavoriteCount}
	if state.Version == 0 {
		return result, nil
	}
	event := NewActionChangedEvent(userID, state.VideoID, state.ActionType, state.Active, state.IdempotencyKey)
	event.Version = state.Version
	event.EffectsOnCommit = true
	if err := s.actionPublisher.PublishActionChanged(ctx, event); err != nil {
		// 发布超时也可能已入队，不能生成新版本或用客户端原始参数覆盖 Lua 判定的状态。
		action, count, delta, writeErr := s.repo.SetAction(ctx, userID, state.VideoID, state.ActionType, state.Active, state.IdempotencyKey, state.Version)
		_ = s.actionStateStore.ClearAction(ctx, event)
		if writeErr != nil {
			return nil, actionWriteError(writeErr)
		}
		result.Active = action.Active()
		if state.ActionType == domaininteraction.ActionTypeLike {
			result.LikeCount = count
		} else {
			result.FavoriteCount = count
		}
		// ACK 丢失时消息也可能已被消费，只有真正修改数据库的一方产生增量。
		if err := s.recordActionChange(ctx, action, delta, event.OccurredAt); err != nil {
			log.Printf("record like notification failed: %v", err)
		}
	} else {
		_ = s.actionStateStore.MarkActionPublished(ctx, event)
	}
	return result, nil
}

func actionWriteError(err error) error {
	if errors.Is(err, domaininteraction.ErrVideoNotFound) {
		return domaininteraction.ErrVideoNotFound
	}
	return ErrUpdateInteractionFailed
}

func (s *Service) recordActionChange(ctx context.Context, action *domaininteraction.Action, delta int, at time.Time) error {
	if delta == 0 {
		return nil
	}
	if s.hotScoreRecorder != nil {
		weight := hotScoreFavoriteWeight
		if action.ActionType == domaininteraction.ActionTypeLike {
			weight = hotScoreLikeWeight
		}
		if at.IsZero() {
			at = time.Now()
		}
		if err := s.hotScoreRecorder.AddHotScore(ctx, action.VideoID, weight*delta, at); err != nil {
			log.Printf("record action hot score failed: %v", err)
		}
	}
	if action.ActionType == domaininteraction.ActionTypeLike && delta > 0 {
		return s.notifyLike(ctx, action)
	}
	return nil
}

func (s *Service) recordHotScore(ctx context.Context, videoID int64, scoreDelta int) {
	recordHotScore(ctx, s.hotScoreRecorder, videoID, scoreDelta)
}

func (s *Service) syncCommentCount(ctx context.Context, videoID int64, commentCount int) {
	if s.statCache == nil || videoID <= 0 {
		return
	}
	_ = s.statCache.SetCommentCount(ctx, videoID, commentCount)
}

func recordHotScore(ctx context.Context, recorder HotScoreRecorder, videoID int64, scoreDelta int) {
	if recorder == nil || scoreDelta == 0 {
		return
	}
	_ = recorder.AddHotScore(ctx, videoID, scoreDelta, time.Now())
}

func NewActionChangedEvent(userID int64, videoID int64, actionType string, active bool, idempotencyKey string) *ActionChangedEvent {
	return &ActionChangedEvent{
		EventID:        newEventID(),
		UserID:         userID,
		VideoID:        videoID,
		ActionType:     actionType,
		Active:         active,
		IdempotencyKey: strings.TrimSpace(idempotencyKey),
		OccurredAt:     time.Now().UTC(),
	}
}

func (s *Service) notifyLike(ctx context.Context, action *domaininteraction.Action) error {
	if s.messageWriter == nil || action == nil {
		return nil
	}
	authorID, err := s.repo.GetVideoAuthorID(ctx, action.VideoID)
	if errors.Is(err, domaininteraction.ErrVideoNotFound) || authorID == action.UserID {
		return nil
	}
	if err != nil {
		return err
	}
	eventID := fmt.Sprintf("interaction:like:%d:%d", action.VideoID, action.UserID)
	return s.createInteractionMessage(ctx, authorID, domainmessage.TypeLike, "收到点赞", "点赞了你的视频", eventID, action.UserID)
}

func (s *Service) notifyComment(ctx context.Context, comment *domaininteraction.Comment) {
	if s.messageWriter == nil || comment == nil {
		return
	}
	authorID, err := s.repo.GetVideoAuthorID(ctx, comment.VideoID)
	if err != nil || authorID == comment.UserID {
		return
	}
	eventID := fmt.Sprintf("interaction:comment:%d", comment.ID)
	s.createInteractionMessage(ctx, authorID, domainmessage.TypeComment, "收到评论", comment.Content, eventID, comment.UserID)
}

func (s *Service) createInteractionMessage(ctx context.Context, userID int64, messageType string, title string, content string, eventID string, actorID int64) error {
	actor, _ := s.repo.GetUserProfile(ctx, actorID)
	if writer, ok := s.messageWriter.(ActorMessageWriter); ok {
		actorNickname := ""
		actorAvatarURL := ""
		if actor != nil {
			actorNickname = actor.Nickname
			actorAvatarURL = actor.AvatarURL
		}
		_, err := writer.CreateFromActorEvent(ctx, userID, messageType, title, content, eventID, eventID, actorID, actorNickname, actorAvatarURL)
		return err
	}
	actorName := fmt.Sprintf("用户 %d", actorID)
	if actor != nil && actor.Nickname != "" {
		actorName = actor.Nickname
	}
	_, err := s.messageWriter.CreateFromEvent(ctx, userID, messageType, title, fmt.Sprintf("%s %s", actorName, content), eventID, eventID)
	return err
}

func newEventID() string {
	content := make([]byte, 12)
	if _, err := rand.Read(content); err == nil {
		return hex.EncodeToString(content)
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

// normalizeCommentLimit 统一评论分页默认值和最大值。
func normalizeCommentLimit(limit int) int {
	if limit <= 0 {
		return defaultCommentLimit
	}
	if limit > domaininteraction.MaxLimit {
		return domaininteraction.MaxLimit
	}
	return limit
}

// parseCommentCursor 解析上一页返回的游标，游标内保存最后一条评论的排序字段。
func parseCommentCursor(raw string) (*domaininteraction.CommentCursor, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}

	content, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		content, err = base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return nil, domaininteraction.ErrInvalidCursor
		}
	}

	var payload commentCursorPayload
	if err := json.Unmarshal(content, &payload); err != nil {
		return nil, domaininteraction.ErrInvalidCursor
	}

	createdAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(payload.CreatedAt))
	if err != nil || payload.CommentID <= 0 {
		return nil, domaininteraction.ErrInvalidCursor
	}

	return &domaininteraction.CommentCursor{
		CreatedAt: createdAt,
		CommentID: payload.CommentID,
	}, nil
}

// encodeCommentCursor 把当前页最后一条评论的排序字段编码成下一页游标。
func encodeCommentCursor(cursor *domaininteraction.CommentCursor) string {
	if cursor == nil || cursor.CommentID <= 0 || cursor.CreatedAt.IsZero() {
		return ""
	}

	content, err := json.Marshal(commentCursorPayload{
		CreatedAt: cursor.CreatedAt.UTC().Format(time.RFC3339Nano),
		CommentID: cursor.CommentID,
	})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(content)
}
