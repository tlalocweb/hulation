package unified

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"
)

func (s *Server) startOriginProxySocket() error {
	path := s.originProxySocket
	listener, err := net.Listen("unix", path)
	if errors.Is(err, syscall.EADDRINUSE) {
		if err := removeStoppedOriginSocket(path); err != nil {
			return err
		}
		listener, err = net.Listen("unix", path)
	}
	if err != nil {
		return fmt.Errorf("listen on origin proxy socket: %w", err)
	}
	if err := os.Chmod(path, 0660); err != nil {
		listener.Close()
		return fmt.Errorf("restrict origin proxy socket permissions: %w", err)
	}
	go func() {
		if err := s.httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Errorf("origin proxy socket server error: %v", err)
		}
	}()
	return nil
}

func removeStoppedOriginSocket(path string) error {
	old, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if old.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("origin proxy socket path contains a non-socket file")
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		conn.Close()
		return fmt.Errorf("origin proxy socket already has a listener")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("inspect existing origin proxy socket: %w", err)
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(old, current) {
		return fmt.Errorf("origin proxy socket changed during startup")
	}
	return os.Remove(path)
}
