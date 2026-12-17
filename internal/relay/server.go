package relay

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Server sends bursts and status to every connected decoder. A decoder that
// cannot keep up loses bursts (counted in its Status.Dropped) instead of
// slowing the radio down.
type Server struct {
	Log *slog.Logger

	mu      sync.Mutex
	clients map[*client]struct{}
}

type msg struct {
	typ     byte
	payload []byte
}

type client struct {
	conn    net.Conn
	ch      chan msg
	dropped atomic.Uint64
}

// Serve accepts decoders until ctx ends.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		c := &client{conn: conn, ch: make(chan msg, 64)}
		s.mu.Lock()
		if s.clients == nil {
			s.clients = map[*client]struct{}{}
		}
		s.clients[c] = struct{}{}
		n := len(s.clients)
		s.mu.Unlock()
		s.Log.Info("decoder connected", "remote", conn.RemoteAddr().String(), "clients", n)
		go s.write(ctx, c)
	}
}

func (s *Server) write(ctx context.Context, c *client) {
	defer func() {
		c.conn.Close()
		s.mu.Lock()
		delete(s.clients, c)
		n := len(s.clients)
		s.mu.Unlock()
		s.Log.Info("decoder disconnected", "remote", c.conn.RemoteAddr().String(), "clients", n)
	}()
	w := bufio.NewWriterSize(c.conn, 64*1024)
	c.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if writeHello(w) != nil || w.Flush() != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-c.ch:
			c.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if writeMsg(w, m.typ, m.payload) != nil || w.Flush() != nil {
				return
			}
		}
	}
}

// Clients is the number of connected decoders.
func (s *Server) Clients() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clients)
}

// Burst queues a burst for every decoder. iq is copied.
func (s *Server) Burst(iq []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.clients) == 0 {
		return
	}
	p := append([]byte(nil), iq...)
	for c := range s.clients {
		select {
		case c.ch <- msg{typeBurst, p}:
		default:
			c.dropped.Add(1)
		}
	}
}

// Status queues a status message for every decoder, with its own drop count.
func (s *Server) Status(st Status) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		cs := st
		cs.Dropped = c.dropped.Swap(0)
		select {
		case c.ch <- msg{typeStatus, encodeStatus(cs)}:
		default:
			c.dropped.Add(cs.Dropped)
		}
	}
}
