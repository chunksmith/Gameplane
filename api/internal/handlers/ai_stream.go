package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

const (
	aiDeltaGap   = 60 * time.Millisecond
	aiStreamPing = 25 * time.Second
)

type aiActivity struct {
	Kind  string `json:"kind"`
	Tool  string `json:"tool,omitempty"`
	Count int    `json:"count,omitempty"`
}

type aiFrame struct {
	Text     string            `json:"text,omitempty"`
	Agents   map[string]string `json:"agents,omitempty"`
	Activity *aiActivity       `json:"activity,omitempty"`
	Flush    bool              `json:"flush,omitempty"`
}

type aiStream struct {
	text     string
	agents   map[string]string
	activity *aiActivity
	last     time.Time
	subs     map[chan []byte]struct{}
}

func (s *aiStream) frame() aiFrame {
	return aiFrame{Text: s.text, Agents: s.agents, Activity: s.activity}
}

func (s *aiStream) empty() bool {
	return s.text == "" && len(s.agents) == 0 && s.activity == nil
}

func (s *aiStream) publish(frame aiFrame) {
	for ch := range s.subs {
		out := frame
		select {
		case queued := <-ch:
			out.Flush = out.Flush || bytes.Contains(queued, []byte(`"flush":true`))
		default:
		}
		data, err := json.Marshal(out)
		if err != nil {
			return
		}
		select {
		case ch <- data:
		default:
		}
	}
}

func (h *aiHandler) streamFor(id string) *aiStream {
	if h.streams == nil {
		h.streams = map[string]*aiStream{}
	}
	s := h.streams[id]
	if s == nil {
		s = &aiStream{subs: map[chan []byte]struct{}{}}
		h.streams[id] = s
	}
	return s
}

func (h *aiHandler) pushText(id, delta string) {
	h.pushAgentText(id, "", delta)
}

func (h *aiHandler) pushAgentText(id, parent, delta string) {
	if delta == "" {
		return
	}
	h.streamMu.Lock()
	defer h.streamMu.Unlock()
	s := h.streamFor(id)
	if parent == "" {
		s.text += delta
	} else {
		if s.agents == nil {
			s.agents = map[string]string{}
		}
		s.agents[parent] += delta
	}
	if time.Since(s.last) < aiDeltaGap {
		return
	}
	s.last = time.Now()
	s.publish(s.frame())
}

func (h *aiHandler) pushActivity(id string, next aiActivity) {
	h.streamMu.Lock()
	defer h.streamMu.Unlock()
	s := h.streamFor(id)
	fresh := s.activity == nil || s.activity.Kind != next.Kind || next.Tool != ""
	if fresh {
		s.activity = &next
	} else {
		s.activity.Count += next.Count
	}
	if !fresh && time.Since(s.last) < aiDeltaGap {
		return
	}
	s.last = time.Now()
	s.publish(s.frame())
}

func (h *aiHandler) clearActivity(id string) {
	h.streamMu.Lock()
	defer h.streamMu.Unlock()
	s := h.streams[id]
	if s == nil || s.activity == nil {
		return
	}
	s.activity = nil
	s.publish(s.frame())
}

func (h *aiHandler) dropAgent(id, parent string) {
	h.streamMu.Lock()
	defer h.streamMu.Unlock()
	if s := h.streams[id]; s != nil {
		delete(s.agents, parent)
	}
}

func (h *aiHandler) pushDone(id string) {
	h.streamMu.Lock()
	if s := h.streams[id]; s != nil {
		s.agents, s.activity = nil, nil
	}
	h.streamMu.Unlock()
	h.pushFlush(id)
}

func (h *aiHandler) pushFlush(id string) {
	h.streamMu.Lock()
	defer h.streamMu.Unlock()
	s := h.streams[id]
	if s == nil {
		return
	}
	s.text, s.last = "", time.Time{}
	s.publish(aiFrame{Agents: s.agents, Activity: s.activity, Flush: true})
	if len(s.subs) == 0 && s.empty() {
		delete(h.streams, id)
	}
}

func (h *aiHandler) subscribe(id string) (chan []byte, string, func()) {
	ch := make(chan []byte, 1)
	h.streamMu.Lock()
	defer h.streamMu.Unlock()
	s := h.streamFor(id)
	s.subs[ch] = struct{}{}
	return ch, s.text, func() {
		h.streamMu.Lock()
		defer h.streamMu.Unlock()
		delete(s.subs, ch)
		if len(s.subs) == 0 && s.empty() && h.streams[id] == s {
			delete(h.streams, id)
		}
	}
}

func (h *aiHandler) snapshot(id string) []byte {
	h.streamMu.Lock()
	defer h.streamMu.Unlock()
	s := h.streams[id]
	if s == nil || s.empty() {
		return nil
	}
	data, err := json.Marshal(s.frame())
	if err != nil {
		return nil
	}
	return data
}

func (h *aiHandler) sse(w http.ResponseWriter, req *http.Request) {
	conv, ok := h.load(w, req, false)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, _, unsubscribe := h.subscribe(conv.ID)
	defer unsubscribe()
	flusher.Flush()
	if data := h.snapshot(conv.ID); data != nil && !aiSSE(w, flusher, data) {
		return
	}
	ping := time.NewTicker(aiStreamPing)
	defer ping.Stop()
	for {
		select {
		case <-req.Context().Done():
			return
		case data := <-ch:
			if !aiSSE(w, flusher, data) {
				return
			}
		case <-ping.C:
			if !aiSSE(w, flusher, nil) {
				return
			}
		}
	}
}

func aiSSE(w http.ResponseWriter, flusher http.Flusher, data []byte) bool {
	var err error
	if data == nil {
		_, err = fmt.Fprint(w, ": ping\n\n")
	} else {
		_, err = fmt.Fprintf(w, "data: %s\n\n", data)
	}
	flusher.Flush()
	return err == nil
}
