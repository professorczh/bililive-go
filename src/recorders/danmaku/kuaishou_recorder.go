package danmaku

import (
	"context"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/bililive-go/bililive-go/src/configs"
	"github.com/bililive-go/bililive-go/src/recorders/danmaku/kuaishou"
)

// KuaishouDanmakuRecorder 快手弹幕录制器
type KuaishouDanmakuRecorder struct {
	baseRecorder
	roomID  string
	cookies string
	client  *kuaishou.KuaishouClient
}

// NewKuaishouDanmakuRecorder 创建快手弹幕录制器
func NewKuaishouDanmakuRecorder(roomID, cookies, outputFile string, cfg configs.DanmakuConfig, logger *logrus.Entry) *KuaishouDanmakuRecorder {
	return &KuaishouDanmakuRecorder{
		baseRecorder: baseRecorder{
			outputFile: outputFile,
			cfg:        cfg,
			logger:     logger,
		},
		roomID:  roomID,
		cookies: cookies,
	}
}

// Start 开始弹幕录制
func (r *KuaishouDanmakuRecorder) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.running {
		return nil
	}

	startAt := time.Now()

	assWriter, err := NewAssWriter(r.outputFile, startAt, r.cfg, "Kuaishou Danmaku")
	if err != nil {
		return err
	}
	r.assWriter = assWriter
	r.startAt = startAt

	var onGift func(user, giftName string, num int)
	if r.cfg.RecordGift == nil || *r.cfg.RecordGift {
		onGift = func(user, giftName string, num int) {
			r.addGift(time.Now(), user, giftName, num, 0, "")
		}
	}

	r.client = kuaishou.NewKuaishouClient(r.roomID, r.cookies, r.onDanmaku, onGift, r.logger)

	if err := r.client.Start(ctx); err != nil {
		assWriter.Close()
		r.assWriter = nil
		return err
	}

	r.running = true
	r.logger.Info("快手弹幕录制已启动")

	return nil
}

// Stop 停止弹幕录制
func (r *KuaishouDanmakuRecorder) Stop() {
	w := r.stopBase()
	r.mu.Lock()
	c := r.client
	r.client = nil
	r.mu.Unlock()
	if c != nil {
		c.Stop()
	}
	if w != nil {
		w.Close()
	}
	r.logger.Infof("快手弹幕录制已停止，共录制 %d 条弹幕", r.GetCount())
}

func (r *KuaishouDanmakuRecorder) onDanmaku(username, content string) {
	r.addDanmaku(time.Now(), username, content, 0xFFFFFF)
}
