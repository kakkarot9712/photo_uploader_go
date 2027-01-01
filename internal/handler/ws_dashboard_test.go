package handler_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"photo-vault/internal/auth"
	"photo-vault/internal/gallery"
	"photo-vault/internal/handler"
	"photo-vault/internal/server"
	"photo-vault/internal/store"
	"photo-vault/internal/upload"
)

func TestDashboardWebSocketAuthSnapshotAndCommands(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hash, err := auth.HashPassword("supersecretpass")
	if err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(st, "admin", hash, strings.Repeat("s", 32), time.Hour)
	fs := &fakeStorage{objects: make(map[string][]byte)}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	uploadSvc := upload.NewService(st, fs, nil, logger, upload.Config{
		MaxUploadSizeBytes: 1024 * 1024,
		MaxBatchSize:       10,
		MaxStorageBytes:    10 * 1024 * 1024,
		PresignedURLTTL:    10 * time.Minute,
		AllowedMIMETypes:   []string{"image/jpeg"},
	})
	// Pre-populate usage cache so the first WS frame contains usage immediately.
	if _, err := uploadSvc.GetUsage(ctx, false); err != nil {
		t.Fatal(err)
	}

	syncWorker := gallery.NewWorker(st, nil, nil, logger, time.Second)
	warmer := gallery.NewCacheWarmer(nil, logger)
	wsHandler := handler.NewDashboardWSHandler(authSvc, uploadSvc, syncWorker, warmer, []string{"https://app.example"}, logger)

	h := server.NewHandler(server.Dependencies{
		Logger:             logger,
		AuthSvc:            authSvc,
		CORSAllowedOrigins: []string{"https://app.example"},
		Auth:               handler.NewAuthHandler(authSvc, auth.NewLoginRateLimiter(5, time.Minute), false, logger),
		Uploads:            handler.NewUploadHandler(uploadSvc, logger),
		Photos:             handler.NewPhotoHandler(fs, uploadSvc, syncWorker, 10*time.Minute, logger),
		Storage:            handler.NewStorageHandler(uploadSvc, logger),
		Gallery:            handler.NewGalleryHandler(syncWorker, logger),
		DashboardWS:        wsHandler,
		Meta:               handler.NewMetaHandler("test", "", uploadSvc),
		Health:             handler.NewHealthHandler(func(context.Context) error { return nil }, func(context.Context) error { return nil }, time.Minute),
	})

	ts := httptest.NewServer(h)
	defer ts.Close()

	// 1. Unauthenticated upgrade -> 401.
	resp, err := http.Get(ts.URL + "/api/v1/dashboard/ws")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", resp.StatusCode)
	}

	// Obtain session token.
	sessionToken, _, err := authSvc.Login(ctx, "admin", "supersecretpass")
	if err != nil {
		t.Fatal(err)
	}

	// 2. Dial raw TCP to test RFC 6455 upgrade via Sec-WebSocket-Protocol (no token echoed).
	addr := strings.TrimPrefix(ts.URL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	upgradeReq := "GET /api/v1/dashboard/ws HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: " + wsKey + "\r\n" +
		"Sec-WebSocket-Protocol: photovault-v1, bearer." + sessionToken + "\r\n\r\n"
	if _, err := conn.Write([]byte(upgradeReq)); err != nil {
		t.Fatal(err)
	}

	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 Switching Protocols, got %q err=%v", statusLine, err)
	}
	var echoedProto string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "sec-websocket-protocol:") {
			echoedProto = strings.TrimSpace(strings.SplitN(line, ":", 2)[1])
		}
	}
	if echoedProto != "photovault-v1" {
		t.Fatalf("expected only photovault-v1 echoed (never bearer token), got %q", echoedProto)
	}

	// Read immediate snapshot frame.
	op, payload, err := readServerWSFrame(br)
	if err != nil || op != 0x1 {
		t.Fatalf("expected text snapshot frame, got op=%d err=%v", op, err)
	}
	var snap handler.DashboardSnapshot
	if err := json.Unmarshal(payload, &snap); err != nil {
		t.Fatalf("invalid snapshot JSON: %v (%s)", err, string(payload))
	}
	if snap.Type != "snapshot" || snap.Usage == nil || snap.Gallery == nil || snap.Staging == nil || snap.CacheWarm == nil {
		t.Fatalf("unexpected dashboard snapshot: %+v", snap)
	}

	// Send masked ping -> expect pong.
	writeMaskedClientFrame(t, conn, 0x9, []byte("hi"))
	op, payload, err = readServerWSFrame(br)
	if err != nil || op != 0xA || string(payload) != "hi" {
		t.Fatalf("expected pong hi, got op=%d payload=%q err=%v", op, string(payload), err)
	}

	// Send masked refresh command -> expect fresh snapshot.
	writeMaskedClientFrame(t, conn, 0x1, []byte(`{"type":"refresh"}`))
	op, payload, err = readServerWSFrame(br)
	if err != nil || op != 0x1 || !strings.Contains(string(payload), `"type":"snapshot"`) {
		t.Fatalf("expected refresh snapshot, got op=%d payload=%q err=%v", op, string(payload), err)
	}
}

func readServerWSFrame(r *bufio.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	op := hdr[0] & 0x0F
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	payload := make([]byte, int(length))
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return op, payload, nil
}

func writeMaskedClientFrame(t *testing.T, conn net.Conn, opcode byte, payload []byte) {
	t.Helper()
	mask := [4]byte{0x12, 0x34, 0x56, 0x78}
	hdr := []byte{0x80 | opcode, 0x80 | byte(len(payload))}
	if _, err := conn.Write(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(mask[:]); err != nil {
		t.Fatal(err)
	}
	masked := make([]byte, len(payload))
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	if _, err := conn.Write(masked); err != nil {
		t.Fatal(err)
	}
}
