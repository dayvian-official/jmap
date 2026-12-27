package jmap

import (
	"net/http"
	"time"
)

// SetPushClient lets tests reach a server on this computer.
func (p *Push) SetPushClient(c *http.Client) { p.client = c }

// SetEventGap makes tests faster.
func (s *Server) SetEventGap(d time.Duration) { s.start(); s.eventGap = d }

func (s *Server) SetEventTimeout(d time.Duration) { s.start(); s.eventTimeout = d }

func (o *WebSocket) SetIdle(d time.Duration) { o.idle = d }
