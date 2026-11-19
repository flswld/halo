//go:build !linux && !windows && !(darwin && cgo)

package logger

// getThreadId 在线程 ID 不可用时返回 N/A
func (l *Logger) getThreadId() (threadId string) {
	return "N/A"
}
