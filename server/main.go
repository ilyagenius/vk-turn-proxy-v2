package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/pion/dtls/v3"
	"github.com/pion/dtls/v3/pkg/crypto/selfsign"
)

// streamEntry holds one DTLS connection and its stream ID.
type streamEntry struct {
	id   byte
	conn net.Conn
}

// UserSession represents a single client (identified by 16-byte session ID).
// All DTLS streams from the same client share one backend UDP connection to WireGuard.
type UserSession struct {
	ID          string
	Conns       []streamEntry
	BackendConn net.Conn
	BackendLock sync.Mutex // protects SetWriteDeadline+Write on BackendConn
	Manager     *SessionManager
	Ctx         context.Context
	Cancel      context.CancelFunc
	Lock        sync.RWMutex
}

// AddConn adds a DTLS connection to the session. If a connection with the same
// stream ID already exists, it is evicted (closed and replaced).
func (s *UserSession) AddConn(id byte, conn net.Conn) {
	s.Lock.Lock()
	defer s.Lock.Unlock()

	for i, entry := range s.Conns {
		if entry.id == id {
			entry.conn.Close()
			s.Conns[i].conn = conn
			log.Printf("[session %s] stream %d reconnected (evicted old)", s.ID, id)
			return
		}
	}
	s.Conns = append(s.Conns, streamEntry{id: id, conn: conn})
	log.Printf("[session %s] stream %d added (total: %d)", s.ID, id, len(s.Conns))
}

// RemoveConn removes a DTLS connection by stream ID.
func (s *UserSession) RemoveConn(id byte) {
	s.Lock.Lock()
	defer s.Lock.Unlock()

	for i, entry := range s.Conns {
		if entry.id == id {
			s.Conns = append(s.Conns[:i], s.Conns[i+1:]...)
			log.Printf("[session %s] stream %d removed (remaining: %d)", s.ID, id, len(s.Conns))
			return
		}
	}
}

// backendReaderLoop reads packets from WireGuard and distributes them
// across all active DTLS streams using round-robin.
func (s *UserSession) backendReaderLoop() {
	defer s.Cleanup()

	buf := make([]byte, 1600)
	var lastUsed uint32 = 0

	for {
		s.BackendConn.SetReadDeadline(time.Now().Add(5 * time.Minute))
		n, err := s.BackendConn.Read(buf)
		if err != nil {
			log.Printf("[session %s] backend read error: %v", s.ID, err)
			return
		}

		s.Lock.RLock()
		nConns := uint32(len(s.Conns))
		if nConns == 0 {
			s.Lock.RUnlock()
			continue
		}
		lastUsed = (lastUsed + 1) % nConns
		conn := s.Conns[lastUsed].conn
		s.Lock.RUnlock()

		conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := conn.Write(buf[:n]); err != nil {
			log.Printf("[session %s] DTLS write error: %v", s.ID, err)
			// Don't return — other streams may still be alive.
		}
	}
}

// Cleanup closes the backend connection and all DTLS streams, then removes
// the session from the manager.
func (s *UserSession) Cleanup() {
	s.Cancel()
	s.BackendConn.Close()

	s.Manager.Lock.Lock()
	delete(s.Manager.Sessions, s.ID)
	s.Manager.Lock.Unlock()

	s.Lock.Lock()
	for _, entry := range s.Conns {
		entry.conn.Close()
	}
	s.Conns = nil
	s.Lock.Unlock()

	log.Printf("[session %s] cleaned up", s.ID)
}

// SessionManager maps session IDs to UserSessions.
type SessionManager struct {
	Sessions map[string]*UserSession
	Lock     sync.RWMutex
}

// GetOrCreate returns the existing session for the given ID, or creates a
// new one with a fresh UDP connection to the WireGuard backend.
func (sm *SessionManager) GetOrCreate(ctx context.Context, id string, connectAddr string) (*UserSession, error) {
	sm.Lock.Lock()
	defer sm.Lock.Unlock()

	if session, ok := sm.Sessions[id]; ok {
		return session, nil
	}

	backendConn, err := net.Dial("udp", connectAddr)
	if err != nil {
		return nil, fmt.Errorf("dial backend: %w", err)
	}

	sessionCtx, cancel := context.WithCancel(ctx)
	session := &UserSession{
		ID:          id,
		Conns:       make([]streamEntry, 0),
		BackendConn: backendConn,
		Manager:     sm,
		Ctx:         sessionCtx,
		Cancel:      cancel,
	}
	sm.Sessions[id] = session

	go session.backendReaderLoop()

	log.Printf("[session %s] created (backend -> %s)", id, connectAddr)
	return session, nil
}

func main() {
	listen := flag.String("listen", "0.0.0.0:56000", "DTLS listen address (ip:port)")
	connect := flag.String("connect", "", "WireGuard backend address (ip:port)")

	// Also accept CONNECT_ADDR from environment (for Docker compatibility).
	flag.Parse()
	if *connect == "" {
		*connect = os.Getenv("CONNECT_ADDR")
	}
	if *connect == "" {
		log.Fatal("backend address required: use -connect flag or CONNECT_ADDR env var")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigCh
		log.Println("shutting down...")
		cancel()
		<-sigCh
		os.Exit(1)
	}()

	certificate, err := selfsign.GenerateSelfSigned()
	if err != nil {
		log.Fatalf("generate cert: %v", err)
	}

	config := &dtls.Config{
		Certificates:          []tls.Certificate{certificate},
		ExtendedMasterSecret:  dtls.RequireExtendedMasterSecret,
		CipherSuites:          []dtls.CipherSuiteID{dtls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		ConnectionIDGenerator: dtls.RandomCIDGenerator(8),
	}

	addr, err := net.ResolveUDPAddr("udp", *listen)
	if err != nil {
		log.Fatalf("resolve listen addr: %v", err)
	}

	listener, err := dtls.Listen("udp", addr, config)
	if err != nil {
		log.Fatalf("dtls listen: %v", err)
	}
	context.AfterFunc(ctx, func() { listener.Close() })

	log.Printf("vk-turn-proxy-v2 server listening on %s, backend %s", *listen, *connect)

	sm := &SessionManager{Sessions: make(map[string]*UserSession)}

	var wg sync.WaitGroup
	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		default:
		}

		conn, err := listener.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				wg.Wait()
				return
			default:
			}
			log.Printf("accept error: %v", err)
			continue
		}

		wg.Add(1)
		go func(conn net.Conn) {
			defer wg.Done()
			handleConn(ctx, conn, sm, *connect)
		}(conn)
	}
}

func handleConn(ctx context.Context, conn net.Conn, sm *SessionManager, connectAddr string) {
	defer conn.Close()

	// DTLS handshake
	dtlsConn, ok := conn.(*dtls.Conn)
	if !ok {
		log.Println("not a DTLS connection")
		return
	}
	hsCtx, hsCancel := context.WithTimeout(ctx, 30*time.Second)
	if err := dtlsConn.HandshakeContext(hsCtx); err != nil {
		log.Printf("handshake error from %s: %v", conn.RemoteAddr(), err)
		hsCancel()
		return
	}
	hsCancel()

	// Phase 1: Read 17-byte session header [16 UUID + 1 stream ID]
	idBuf := make([]byte, 17)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(conn, idBuf); err != nil {
		log.Printf("session header read error from %s: %v", conn.RemoteAddr(), err)
		return
	}
	conn.SetReadDeadline(time.Time{})

	sessionID := fmt.Sprintf("%x", idBuf[:16])
	streamID := idBuf[16]

	log.Printf("stream %d from %s -> session %s", streamID, conn.RemoteAddr(), sessionID)

	session, err := sm.GetOrCreate(ctx, sessionID, connectAddr)
	if err != nil {
		log.Printf("session create error: %v", err)
		return
	}

	session.AddConn(streamID, conn)
	defer session.RemoveConn(streamID)

	// Upstream loop: read from this DTLS stream, write to shared WireGuard backend
	buf := make([]byte, 1600)
	for {
		conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
		n, err := conn.Read(buf)
		if err != nil {
			return
		}

		session.BackendLock.Lock()
		session.BackendConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, werr := session.BackendConn.Write(buf[:n])
		session.BackendLock.Unlock()
		if werr != nil {
			return
		}
	}
}
