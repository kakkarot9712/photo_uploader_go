package handler

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"photo-vault/internal/auth"
	"photo-vault/internal/gallery"
	"photo-vault/internal/middleware"
	"photo-vault/internal/upload"
)

const (
	wsGUID             = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsSubprotocol      = "photovault-v1"
	wsMaxInboundBytes  = 64 * 1024
	wsSnapshotInterval = 5 * time.Second
	wsPingInterval     = 20 * time.Second
	wsWriteTimeout     = 10 * time.Second
	wsReadTimeout      = 60 * time.Second
)

// DashboardSnapshot is the compact JSON payload streamed over GET /api/v1/dashboard/ws.
type DashboardSnapshot struct {
	Type       string                        `json:"type"`
	Usage      *upload.UsageReport           `json:"usage,omitempty"`
	Gallery    *gallery.StatusSnapshot       `json:"gallery,omitempty"`
	Staging    *upload.StagingStatusResponse `json:"staging,omitempty"`
	CacheWarm  *gallery.CacheWarmStatus      `json:"cacheWarm,omitempty"`
	ServerTime time.Time                     `json:"serverTime"`
}

// DashboardWSHandler serves live dashboard snapshots over a pure-stdlib RFC 6455 WebSocket.
type DashboardWSHandler struct {
	authSvc            *auth.Service
	uploadSvc          *upload.Service
	galleryWorker      *gallery.Worker
	cacheWarmer        *gallery.CacheWarmer
	corsAllowedOrigins []string
	logger             *slog.Logger

	mu      sync.Mutex
	clients map[chan struct{}]struct{}
}

// NewDashboardWSHandler constructs a DashboardWSHandler.
func NewDashboardWSHandler(
	authSvc *auth.Service,
	uploadSvc *upload.Service,
	galleryWorker *gallery.Worker,
	cacheWarmer *gallery.CacheWarmer,
	corsAllowedOrigins []string,
	logger *slog.Logger,
) *DashboardWSHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &DashboardWSHandler{
		authSvc:            authSvc,
		uploadSvc:          uploadSvc,
		galleryWorker:      galleryWorker,
		cacheWarmer:        cacheWarmer,
		corsAllowedOrigins: corsAllowedOrigins,
		logger:             logger,
		clients:            make(map[chan struct{}]struct{}),
	}
}

// BroadcastUpdate wakes all connected dashboard WebSocket clients to push a fresh snapshot immediately.
func (h *DashboardWSHandler) BroadcastUpdate() {
	h.mu.Lock()
	for ch := range h.clients {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	h.mu.Unlock()
}

// ServeHTTP handles GET /api/v1/dashboard/ws.
func (h *DashboardWSHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.originAllowed(r) {
		writeError(w, http.StatusForbidden, "origin_not_allowed", "websocket origin is not allowed")
		return
	}

	token, selectedProto := extractWSTokenAndProto(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	if _, err := h.authSvc.ValidateSession(r.Context(), token); err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired session")
		return
	}

	if !headerContainsToken(r.Header.Get("Connection"), "upgrade") ||
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		writeError(w, http.StatusBadRequest, "invalid_request", "expected websocket upgrade request")
		return
	}
	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "missing Sec-WebSocket-Key header")
		return
	}

	rc := http.NewResponseController(w)
	conn, rw, err := rc.Hijack()
	if err != nil {
		h.logger.Error("websocket hijack failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal_error", "websocket upgrade failed")
		return
	}
	defer conn.Close()

	accept := computeWSAccept(wsKey)
	var resp strings.Builder
	resp.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	resp.WriteString("Upgrade: websocket\r\n")
	resp.WriteString("Connection: Upgrade\r\n")
	resp.WriteString("Sec-WebSocket-Accept: ")
	resp.WriteString(accept)
	resp.WriteString("\r\n")
	if selectedProto != "" {
		resp.WriteString("Sec-WebSocket-Protocol: ")
		resp.WriteString(selectedProto)
		resp.WriteString("\r\n")
	}
	resp.WriteString("\r\n")

	_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	if _, err := rw.WriteString(resp.String()); err != nil {
		return
	}
	if err := rw.Flush(); err != nil {
		return
	}

	notifyCh := make(chan struct{}, 1)
	h.registerClient(notifyCh)
	defer h.unregisterClient(notifyCh)

	ws := &wsConn{conn: conn, r: rw.Reader}
	done := make(chan struct{})
	defer close(done)

	// Send initial snapshot immediately without waiting for cold R2 calls.
	if err := h.sendSnapshot(r.Context(), ws); err != nil {
		return
	}

	// Reader goroutine handles client close, ping/pong, and on-demand refresh commands.
	go func() {
		defer func() {
			select {
			case <-done:
			default:
				_ = conn.Close()
			}
		}()
		for {
			_ = conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
			opcode, payload, err := ws.readFrame()
			if err != nil {
				return
			}
			switch opcode {
			case 0x8: // close
				_ = ws.writeFrame(0x8, nil)
				return
			case 0x9: // ping
				if err := ws.writeFrame(0xA, payload); err != nil {
					return
				}
			case 0xA: // pong
			case 0x1: // text command
				var cmd struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(payload, &cmd) == nil && cmd.Type == "refresh" {
					select {
					case notifyCh <- struct{}{}:
					default:
					}
				}
			}
		}
	}()

	snapTicker := time.NewTicker(wsSnapshotInterval)
	defer snapTicker.Stop()
	pingTicker := time.NewTicker(wsPingInterval)
	defer pingTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			_ = ws.writeFrame(0x8, nil)
			return
		case <-notifyCh:
			if err := h.sendSnapshot(r.Context(), ws); err != nil {
				return
			}
		case <-snapTicker.C:
			if err := h.sendSnapshot(r.Context(), ws); err != nil {
				return
			}
		case <-pingTicker.C:
			if err := ws.writeFrame(0x9, nil); err != nil {
				return
			}
		}
	}
}

func (h *DashboardWSHandler) sendSnapshot(ctx context.Context, ws *wsConn) error {
	snapCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	snap := DashboardSnapshot{
		Type:       "snapshot",
		ServerTime: time.Now().UTC(),
	}
	if h.uploadSvc != nil {
		snap.Usage = h.uploadSvc.GetCachedUsageSnapshot(snapCtx)
		if st, err := h.uploadSvc.GetStagingStatsCached(snapCtx); err == nil {
			snap.Staging = st
		}
	}
	if h.galleryWorker != nil {
		gs := h.galleryWorker.Status()
		snap.Gallery = &gs
	}
	if h.cacheWarmer != nil {
		cw := h.cacheWarmer.Status()
		snap.CacheWarm = &cw
	}

	payload, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return ws.writeFrame(0x1, payload)
}

func (h *DashboardWSHandler) registerClient(ch chan struct{}) {
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
}

func (h *DashboardWSHandler) unregisterClient(ch chan struct{}) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
}

func (h *DashboardWSHandler) originAllowed(r *http.Request) bool {
	origin := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/")
	if origin == "" {
		// Non-browser native clients (e.g. Android OkHttp) omit Origin.
		return true
	}
	for _, allowed := range h.corsAllowedOrigins {
		norm := strings.TrimRight(strings.TrimSpace(allowed), "/")
		if norm == "*" || strings.EqualFold(norm, origin) {
			return true
		}
	}
	if len(h.corsAllowedOrigins) == 0 {
		u, err := url.Parse(origin)
		if err != nil {
			return false
		}
		return strings.EqualFold(u.Host, r.Host)
	}
	return false
}

func extractWSTokenAndProto(r *http.Request) (token, selectedProto string) {
	if tok := middleware.ExtractSessionToken(r); tok != "" {
		if proto := r.Header.Get("Sec-WebSocket-Protocol"); headerContainsToken(proto, wsSubprotocol) {
			return tok, wsSubprotocol
		}
		return tok, ""
	}
	// Browser fallback: Sec-WebSocket-Protocol: photovault-v1, bearer.<token>
	rawProto := r.Header.Get("Sec-WebSocket-Protocol")
	if rawProto == "" {
		return "", ""
	}
	for _, part := range strings.Split(rawProto, ",") {
		p := strings.TrimSpace(part)
		if strings.EqualFold(p, wsSubprotocol) {
			selectedProto = wsSubprotocol
			continue
		}
		if len(p) > 7 && strings.EqualFold(p[:7], "bearer.") {
			tok := strings.TrimSpace(p[7:])
			if tok != "" {
				token = tok
			}
		}
	}
	return token, selectedProto
}

func headerContainsToken(headerVal, token string) bool {
	for _, part := range strings.Split(headerVal, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

func computeWSAccept(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

type wsConn struct {
	conn    net.Conn
	r       *bufio.Reader
	writeMu sync.Mutex
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	_ = c.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	n := len(payload)
	var header [10]byte
	header[0] = 0x80 | (opcode & 0x0F)
	hlen := 2
	switch {
	case n <= 125:
		header[1] = byte(n)
	case n <= 65535:
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:4], uint16(n))
		hlen = 4
	default:
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:10], uint64(n))
		hlen = 10
	}
	if _, err := c.conn.Write(header[:hlen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func (c *wsConn) readFrame() (opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.r, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode = hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if !masked {
		return 0, nil, errors.New("client websocket frame must be masked")
	}
	if length > wsMaxInboundBytes {
		return 0, nil, errors.New("websocket frame exceeds max allowed size")
	}
	var mask [4]byte
	if _, err := io.ReadFull(c.r, mask[:]); err != nil {
		return 0, nil, err
	}
	payload = make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(c.r, payload); err != nil {
			return 0, nil, err
		}
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return opcode, payload, nil
}
