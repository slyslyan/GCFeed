package applicationvideo

import (
	"context"
	"errors"
	"log"
	"time"

	domainvideo "GCFeed/internal/domain/video"
)

// 视频与待发送记录同事务提交。网络请求在事务外进行，允许确认丢失后重投同一视频。
type PublicationOutbox interface {
	FindByID(context.Context, int64) (*domainvideo.Video, error)
	ClaimPublication(context.Context) (int64, error)
	CompletePublication(context.Context, int64) error
}

type PublicationRelay struct {
	store     PublicationOutbox
	publisher PublishedEventPublisher
}

func NewPublicationRelay(store PublicationOutbox, publisher PublishedEventPublisher) *PublicationRelay {
	return &PublicationRelay{store: store, publisher: publisher}
}

func (r *PublicationRelay) PublishVideoPublished(ctx context.Context, event *PublishedEvent) error {
	if err := r.publisher.PublishVideoPublished(ctx, event); err != nil {
		return err
	}
	return r.store.CompletePublication(ctx, event.VideoID)
}

// RetryOne 的认领有时限，进程中断后其他 Worker 可以再次认领。
func (r *PublicationRelay) RetryOne(ctx context.Context) (bool, error) {
	id, err := r.store.ClaimPublication(ctx)
	if err != nil || id == 0 {
		return false, err
	}
	v, err := r.store.FindByID(ctx, id)
	if errors.Is(err, domainvideo.ErrVideoNotFound) {
		return true, r.store.CompletePublication(ctx, id)
	}
	if err != nil {
		return true, err
	}
	event := NewPublishedEvent(v)
	if event == nil {
		return true, errors.New("cannot publish video without a publish time")
	}
	return true, r.PublishVideoPublished(ctx, event)
}

func (r *PublicationRelay) Run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for i := 0; i < 50 && ctx.Err() == nil; i++ {
				found, err := r.RetryOne(ctx)
				if err != nil {
					log.Printf("retry video publication: %v", err)
					break
				}
				if !found {
					break
				}
			}
		}
	}
}
