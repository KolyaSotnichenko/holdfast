package node

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

var (
	// ErrNotRunning: хост із цією текою не запущено.
	ErrNotRunning = errors.New("node: host is not running")
	// ErrToken: запит до сокета без правильного токена (OPS-4).
	ErrToken = errors.New("node: bad token")
)

const (
	controlTimeout = 30 * time.Second
	controlLimit   = 1 << 20
	maxSocketPath  = 100 // межа ОС: 104 байти в macOS, 108 у Linux
)

// Request це команда до запущеного хоста.
type Request struct {
	Token string `json:"token"`
	Cmd   string `json:"cmd"` // status, allow, leave, block, unblock, stop

	Key     string `json:"key,omitempty"`   // простір, власник або згода у hex
	Owner   bool   `json:"owner,omitempty"` // Key це ключ власника
	Quota   uint64 `json:"quota,omitempty"`
	Expires uint64 `json:"expires,omitempty"`
}

// Response це відповідь.
type Response struct {
	Error  string      `json:"error,omitempty"`
	Code   string      `json:"code,omitempty"` // код згоди
	Status *HostStatus `json:"status,omitempty"`
}

// control слухає unix-сокет у теці хоста (OPS-4).
type control struct {
	host  *Host
	ln    net.Listener
	token string
	stop  sync.Once
	wg    sync.WaitGroup
}

func serveControl(h *Host) (*control, error) {
	path := filepath.Join(h.opts.Dir, fileSocket)
	if len(path) > maxSocketPath {
		return nil, fmt.Errorf("node: path %s is too long for a socket, limit %d bytes", path, maxSocketPath)
	}
	secret := make([]byte, 32)
	rand.Read(secret)
	c := &control{host: h, token: hex.EncodeToString(secret)}
	if err := store.WriteFile(filepath.Join(h.opts.Dir, fileToken), []byte(c.token)); err != nil {
		return nil, err
	}
	// Базу вже відкрито, отже, іншого процесу немає, і старий сокет нічий.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var err error
	if c.ln, err = net.Listen("unix", path); err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		c.ln.Close()
		return nil, err
	}
	c.wg.Go(func() {
		for {
			conn, err := c.ln.Accept()
			if err != nil {
				return
			}
			c.wg.Go(func() { c.serve(conn) })
		}
	})
	return c, nil
}

func (c *control) close() {
	c.ln.Close()
	c.wg.Wait()
}

func (c *control) serve(conn net.Conn) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(controlTimeout))
	var req Request
	var resp Response
	err := json.NewDecoder(io.LimitReader(conn, controlLimit)).Decode(&req)
	switch {
	case err != nil:
	case subtle.ConstantTimeCompare([]byte(req.Token), []byte(c.token)) != 1:
		err = ErrToken
	default:
		resp, err = c.host.handle(req)
	}
	if err != nil {
		resp = Response{Error: err.Error()}
	}
	json.NewEncoder(conn).Encode(resp)
	if err == nil && req.Cmd == "stop" {
		c.stop.Do(func() { close(c.host.stop) })
	}
}

// ParseKey розбирає ключ або ідентифікатор: 64 символи hex.
func ParseKey(s string) (key [32]byte, err error) {
	raw, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(raw) != len(key) {
		return key, fmt.Errorf("node: %q is not a 64-digit hex key", s)
	}
	return [32]byte(raw), nil
}

func (h *Host) handle(req Request) (resp Response, err error) {
	var key [32]byte
	if req.Cmd != "status" && req.Cmd != "stop" {
		if key, err = ParseKey(req.Key); err != nil {
			return resp, err
		}
	}
	switch req.Cmd {
	case "status":
		var s HostStatus
		s, err = h.Status()
		resp.Status = &s
	case "allow":
		terms := core.GrantTerms{Quota: req.Quota, Expires: req.Expires}
		if req.Owner {
			terms.Owner = key
		} else {
			terms.Space = key
		}
		resp.Code, err = h.Allow(terms)
	case "leave":
		err = h.Leave(key)
	case "block":
		err = h.Block(key, req.Owner)
	case "unblock":
		err = h.Unblock(key)
	case "stop":
	default:
		err = fmt.Errorf("node: unknown command %q", req.Cmd)
	}
	return resp, err
}

// Call надсилає команду хосту, запущеному з текою dir. Токен бере з неї ж.
func Call(dir string, req Request) (resp Response, err error) {
	token, err := os.ReadFile(filepath.Join(dir, fileToken))
	if err != nil {
		return resp, fmt.Errorf("%w (%s)", ErrNotRunning, dir)
	}
	conn, err := net.DialTimeout("unix", filepath.Join(dir, fileSocket), controlTimeout)
	if err != nil {
		return resp, fmt.Errorf("%w (%s)", ErrNotRunning, dir)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(controlTimeout))
	req.Token = string(token)
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return resp, err
	}
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&resp); err != nil {
		return resp, fmt.Errorf("node: no answer from the host: %w", err)
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}
