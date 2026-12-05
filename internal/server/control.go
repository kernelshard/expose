// control.go handles the client control plane (registration, data-conn parking, heartbeats).

package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/kernelshard/expose/internal/server/protocol"
)

// isClosed checks if the error is due to listener being closed.
func (s *Server) isClosed(err error) bool {
	return errors.Is(err, net.ErrClosed)
}

// startControlPlane accepts incoming client connections (registrations and data sockets)
// and dispatches each to handleControlConnection in a separate goroutine.
func (s *Server) startControlPlane() error {
	fmt.Printf("Control plane listening on %s\n", s.controlListener.Addr().String())

	for {
		conn, err := s.controlListener.Accept()
		if err != nil {
			if s.isClosed(err) {
				return nil // Graceful shutdown
			}
			return err
		}
		go s.handleControlConnection(conn)
	}
}

// registerSubdomain reserves a custom or random subdomain for a new client.
// It initializes the ClientConnection with a dedicated dataConns buffer
// and registers it in the tunnels map.
func (s *Server) registerSubdomain(conn net.Conn, requested string) (string, string, error) {
	secret, err := generateSessionSecret()
	if err != nil {
		return "", "", err
	}

	subdomain := strings.ToLower(strings.TrimSpace(requested))
	if subdomain != "" {
		if err := ValidateSubdomain(subdomain); err != nil {
			return "", "", err
		}

		client := ClientConnection{
			conn:          conn,
			subdomain:     subdomain,
			dataConns:     make(chan net.Conn, defaultDataConnBuffer),
			sessionSecret: secret,
		}
		if _, loaded := s.tunnels.LoadOrStore(subdomain, client); loaded {
			return "", "", fmt.Errorf("subdomain '%s' is already in use", subdomain)
		}
		return subdomain, secret, nil
	}

	// generate random subdomain, retry 5 times in case of collision

	for range 5 {
		sub, err := GenerateReadableSubdomain()
		if err != nil {
			return "", "", err
		}
		client := ClientConnection{
			conn:          conn,
			subdomain:     sub,
			dataConns:     make(chan net.Conn, defaultDataConnBuffer),
			sessionSecret: secret,
		}
		if _, loaded := s.tunnels.LoadOrStore(sub, client); !loaded {
			return sub, secret, nil
		}
	}

	return "", "", fmt.Errorf("failed to generate unique subdomain")
}

// handleControlConnection processes an incoming client socket.
// It handles two distinct connection types:
//  1. Data connection (TypeData): stores the socket in the tenant's dataConns buffer
//     for proxying incoming public HTTP visitors.
//  2. Control connection (default): registers the subdomain, replies with the public URL,
//     and stays open to monitor client lifecycle and detect disconnects.
func (s *Server) handleControlConnection(conn net.Conn) {
	req, err := s.readHandshake(conn)
	if err != nil {
		conn.Close()
		return
	}

	if req.Type == protocol.TypeData {
		s.parkDataConnection(conn, req)
		return
	}

	s.handleControlRegistration(conn, req)
}

func (s *Server) readHandshake(conn net.Conn) (protocol.TunnelRequest, error) {
	_ = conn.SetReadDeadline(time.Now().Add(s.handshakeTimeout))
	limitedReader := io.LimitReader(conn, int64(s.maxHandshakeBytes))

	var req protocol.TunnelRequest
	if err := json.NewDecoder(limitedReader).Decode(&req); err != nil {
		return protocol.TunnelRequest{}, err
	}

	_ = conn.SetReadDeadline(time.Time{})
	return req, nil
}

func (s *Server) parkDataConnection(conn net.Conn, req protocol.TunnelRequest) {
	val, ok := s.tunnels.Load(req.Subdomain)
	if !ok {
		conn.Close() // Subdomain not registered, reject
		return
	}

	client := val.(ClientConnection)

	// Verify that this data socket holds the secret for his tunnel
	if subtle.ConstantTimeCompare([]byte(req.SessionSecret), []byte(client.sessionSecret)) != 1 {
		conn.Close() // Invalid session secret
		return
	}

	select {
	case client.dataConns <- conn:
		return // Parked in tenant's pool
	default:
		conn.Close() // Buffer full (10 sockets already waiting), drop excess
		return
	}
}

func (s *Server) handleControlRegistration(conn net.Conn, req protocol.TunnelRequest) {
	defer conn.Close()

	if s.token != "" {
		matchedVal := subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.token))
		if matchedVal != 1 {
			errUnauthorizedResp := protocol.TunnelResponse{Error: protocol.ErrUnauthorized}
			_ = json.NewEncoder(conn).Encode(&errUnauthorizedResp)
			return
		}
	}

	subdomain, sessionSecret, err := s.registerSubdomain(conn, req.Subdomain)
	if err != nil {
		_ = json.NewEncoder(conn).Encode(protocol.TunnelResponse{Error: err.Error()})
		return
	}

	defer s.tunnels.Delete(subdomain) // cleanup when connection closes/done

	publicURL := fmt.Sprintf("http://%s.%s:%d", subdomain, s.domain, s.publicPort)
	resp := protocol.TunnelResponse{
		Subdomain:      subdomain,
		PublicURL:      publicURL,
		SessionSecret:  sessionSecret,
		MaxConnections: defaultDataConnBuffer,
	}
	if err := json.NewEncoder(conn).Encode(resp); err != nil {
		return
	}

	s.monitorHeartbeat(conn)
}

func (s *Server) monitorHeartbeat(conn net.Conn) {
	buf := make([]byte, 1024)

	// keeping connection alive to detect disconnects
	// for other cases like ping we try to read again to check
	// that the connection is still alive
	for {
		_ = conn.SetReadDeadline(time.Now().Add(s.controlTimeout))
		if _, err := conn.Read(buf); err != nil {
			return
		}
	}
}

func generateSessionSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
