package apex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// NodeSigner runs helper/apex/sign-helper.mjs as a long-lived child process and
// talks JSON lines to it. The wasm zkLink signer cannot be ported to pure Go
// cheaply; Node executes the original wasm used by the ApeX web client.
//
// The process is started lazily, serialized with a mutex, and restarted once
// if it dies (e.g. the service was started before Node was on PATH).
type NodeSigner struct {
	nodePath   string
	scriptPath string

	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr bytes.Buffer
	seq    int64
}

// NewNodeSigner creates a signer. Empty paths fall back to env APEX_NODE /
// APEX_SIGN_HELPER and then to "node" / "helper/apex/sign-helper.mjs".
func NewNodeSigner(nodePath, scriptPath string) *NodeSigner {
	if strings.TrimSpace(nodePath) == "" {
		nodePath = os.Getenv("APEX_NODE")
	}
	if strings.TrimSpace(nodePath) == "" {
		nodePath = "node"
	}
	if strings.TrimSpace(scriptPath) == "" {
		scriptPath = os.Getenv("APEX_SIGN_HELPER")
	}
	if strings.TrimSpace(scriptPath) == "" {
		scriptPath = "helper/apex/sign-helper.mjs"
	}
	return &NodeSigner{nodePath: nodePath, scriptPath: scriptPath}
}

var (
	defaultSignerOnce sync.Once
	defaultSigner     *NodeSigner
)

// DefaultSigner is the process-wide signer used by order placement.
func DefaultSigner() *NodeSigner {
	defaultSignerOnce.Do(func() { defaultSigner = NewNodeSigner("", "") })
	return defaultSigner
}

type signRequest struct {
	ID       int64  `json:"id"`
	Op       string `json:"op"`
	L1Sig    string `json:"l1Sig,omitempty"`
	Preimage string `json:"preimage,omitempty"`
}

type signResponse struct {
	ID        int64  `json:"id"`
	OK        bool   `json:"ok"`
	Signature string `json:"signature"`
	Pubkey    string `json:"pubkey"`
	Error     string `json:"error"`
}

// Sign signs one order preimage and returns the zkLink signature ("0x"+128 hex).
func (s *NodeSigner) Sign(l1Sig, preimage string) (string, error) {
	if strings.TrimSpace(l1Sig) == "" {
		return "", errors.New("apex signer: empty l1Sig")
	}
	if preimage == "" {
		return "", errors.New("apex signer: empty preimage")
	}
	resp, err := s.roundTrip(signRequest{Op: "sign", L1Sig: l1Sig, Preimage: preimage})
	if err != nil {
		// A dead child process is the most common cause: restart once.
		s.kill()
		resp, err = s.roundTrip(signRequest{Op: "sign", L1Sig: l1Sig, Preimage: preimage})
		if err != nil {
			return "", err
		}
	}
	if !resp.OK {
		return "", fmt.Errorf("apex signer: %s", resp.Error)
	}
	if !strings.HasPrefix(resp.Signature, "0x") || len(resp.Signature) != 130 {
		return "", fmt.Errorf("apex signer: unexpected signature format (len %d)", len(resp.Signature))
	}
	return resp.Signature, nil
}

// Pubkey derives the L2 public key for l1Sig (useful for a one-off sanity check
// against the account's l2Key).
func (s *NodeSigner) Pubkey(l1Sig string) (string, error) {
	resp, err := s.roundTrip(signRequest{Op: "pubkey", L1Sig: l1Sig})
	if err != nil {
		s.kill()
		resp, err = s.roundTrip(signRequest{Op: "pubkey", L1Sig: l1Sig})
		if err != nil {
			return "", err
		}
	}
	if !resp.OK {
		return "", fmt.Errorf("apex signer: %s", resp.Error)
	}
	return resp.Pubkey, nil
}

func (s *NodeSigner) roundTrip(req signRequest) (*signResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensure(); err != nil {
		return nil, err
	}
	s.seq++
	id := s.seq
	req.ID = id
	line, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if _, err := s.stdin.Write(append(line, '\n')); err != nil {
		return nil, fmt.Errorf("apex signer: write: %w", err)
	}

	type readRes struct {
		resp *signResponse
		err  error
	}
	ch := make(chan readRes, 1)
	go func() {
		for {
			raw, err := s.stdout.ReadBytes('\n')
			if err != nil {
				ch <- readRes{err: err}
				return
			}
			var r signResponse
			if json.Unmarshal(bytes.TrimSpace(raw), &r) != nil {
				continue // ignore stray stdout lines
			}
			if r.ID == id {
				ch <- readRes{resp: &r}
				return
			}
		}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			return nil, fmt.Errorf("apex signer: read: %w (%s)", res.err, strings.TrimSpace(s.stderr.String()))
		}
		return res.resp, nil
	case <-time.After(20 * time.Second):
		return nil, errors.New("apex signer: timeout waiting for helper")
	}
}

func (s *NodeSigner) ensure() error {
	if s.cmd != nil {
		return nil
	}
	if _, err := os.Stat(s.scriptPath); err != nil {
		return fmt.Errorf("apex signer: helper not found at %q: %w", s.scriptPath, err)
	}
	cmd := exec.Command(s.nodePath, s.scriptPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("apex signer: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("apex signer: stdout pipe: %w", err)
	}
	s.stderr.Reset()
	cmd.Stderr = &s.stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("apex signer: start %q %q: %w", s.nodePath, s.scriptPath, err)
	}
	s.cmd = cmd
	s.stdin = stdin
	s.stdout = bufio.NewReaderSize(stdout, 64*1024)
	return nil
}

func (s *NodeSigner) kill() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.killLocked()
}

func (s *NodeSigner) killLocked() {
	if s.cmd == nil {
		return
	}
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	_ = s.cmd.Wait()
	s.cmd = nil
	s.stdin = nil
	s.stdout = nil
}

// Close stops the helper process (safe to call multiple times).
func (s *NodeSigner) Close() {
	s.kill()
}
