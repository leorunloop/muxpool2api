package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"muxpool2api/backend/internal/protocol"
)

const sseKeepaliveInterval = 15 * time.Second

// sseWriter 封装并发安全的 SSE 帧写出与定时注释心跳，
// 防止上游长思考或代理空闲超时把流式连接掐断。
type sseWriter struct {
	mu        sync.Mutex
	w         http.ResponseWriter
	rc        *http.ResponseController
	lastWrite time.Time
}

func newSSEWriter(w http.ResponseWriter) *sseWriter {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	return &sseWriter{
		w:         w,
		rc:        rc,
		lastWrite: time.Now(),
	}
}

func (s *sseWriter) WriteSSE(event, data string) error {
	var sb strings.Builder
	if event != "" {
		sb.WriteString("event: ")
		sb.WriteString(event)
		sb.WriteString("\n")
	}
	for _, line := range strings.Split(data, "\n") {
		sb.WriteString("data: ")
		sb.WriteString(line)
		sb.WriteString("\n")
	}
	sb.WriteString("\n")
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := io.WriteString(s.w, sb.String()); err != nil {
		return err
	}
	s.lastWrite = time.Now()
	return s.rc.Flush()
}

func (s *sseWriter) WriteChunk(data string) error {
	return s.WriteSSE("", data)
}

func (s *sseWriter) WriteEvents(events []protocol.SSEEvent) error {
	for _, event := range events {
		if err := s.WriteSSE(event.Event, string(event.Data)); err != nil {
			return err
		}
	}
	return nil
}

func (s *sseWriter) Finish() {
	_ = s.WriteChunk("[DONE]")
}

// StartKeepalive 启动后台 SSE 注释心跳，返回同步停止函数；
// 必须在 handler 返回前通过 defer stop() 停止，确保无并发写 ResponseWriter。
func (s *sseWriter) StartKeepalive(ctx context.Context) func() {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(sseKeepaliveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.mu.Lock()
				if time.Since(s.lastWrite) >= sseKeepaliveInterval {
					_, err := io.WriteString(s.w, ": keepalive\n\n")
					if err == nil {
						s.lastWrite = time.Now()
						_ = s.rc.Flush()
					}
				}
				s.mu.Unlock()
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-stopped
		})
	}
}
