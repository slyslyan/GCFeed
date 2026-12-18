package infravideo

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// 本表只保存尚未确认投递的视频。video_id 是已有主键，不重新分配。
type PendingPublication struct {
	VideoID int64     `gorm:"primaryKey;autoIncrement:false"`
	RetryAt time.Time `gorm:"not null;index"`
}

func (PendingPublication) TableName() string { return "video_publish_outbox" }

func NewWithOutbox(db *gorm.DB) *Repository { return &Repository{db: db, outbox: true} }

// 写入和认领统一用数据库时钟，避免客户端时区或机器时钟差异。
const nextRetry = "DATE_ADD(UTC_TIMESTAMP(3), INTERVAL 30 SECOND)"

func (r *Repository) ClaimPublication(ctx context.Context) (int64, error) {
	var row PendingPublication
	db := r.db.WithContext(ctx)

	result := db.Where("retry_at <= UTC_TIMESTAMP(3)").Order("retry_at, video_id").Limit(1).Find(&row)
	if result.Error != nil || result.RowsAffected == 0 {
		return 0, result.Error
	}
	// 通过条件更新认领，避免在等 MQ 时保持数据库锁。
	claim := db.Model(&row).Where("retry_at <= UTC_TIMESTAMP(3)").Update("retry_at", gorm.Expr(nextRetry))
	if claim.Error != nil || claim.RowsAffected == 0 {
		return 0, claim.Error
	}
	return row.VideoID, nil
}

func (r *Repository) CompletePublication(ctx context.Context, id int64) error {
	return r.db.WithContext(ctx).Where("video_id = ?", id).Delete(&PendingPublication{}).Error
}
