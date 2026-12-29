package agentrunner

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/owainlewis/machinist/internal/runner"
)

const capacityTimeout = 2 * time.Second

var errCapacityConflict = errors.New("capacity unavailable for this claim")

type capacityClaim struct {
	Runner  string `json:"runner"`
	Slot    int    `json:"slot"`
	Nonce   string `json:"nonce"`
	LeaseID string `json:"lease_id,omitempty"`
	RunID   string `json:"run_id,omitempty"`
}

type capacityClient struct {
	http      *http.Client
	directory string
	runner    string
}

func newCapacityClient(socket, directory string) *capacityClient {
	var dialer net.Dialer
	return &capacityClient{
		directory: directory,
		// Runners have opaque bearer tokens, not names. This identity is scoped
		// to one data directory on this host and survives token rotation.
		runner: fmt.Sprintf("machinist-%x", sha256.Sum256([]byte(directory))),
		http: &http.Client{
			Timeout: capacityTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: &http.Transport{
				DisableKeepAlives: true,
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					info, err := os.Stat(socket)
					if err != nil {
						return nil, err
					}
					if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
						return nil, errors.New("capacity_socket must be an owner-only (0600) Unix socket owned by the runner user")
					}
					return dialer.DialContext(ctx, "unix", socket)
				},
			},
		},
	}
}

func (c *capacityClient) post(ctx context.Context, operation string, claim capacityClaim) (string, error) {
	body, err := json.Marshal(claim)
	if err != nil {
		return "", err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://capacity/v1/agent/"+operation, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusConflict:
		return "", errCapacityConflict
	case http.StatusOK:
	default:
		return "", fmt.Errorf("capacity service returned HTTP %d", response.StatusCode)
	}
	var reply struct {
		LeaseID string `json:"lease_id"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 4096))
	if err := decoder.Decode(&reply); err != nil {
		return "", fmt.Errorf("decode capacity response: %w", err)
	}
	if reply.LeaseID == "" || (claim.LeaseID != "" && reply.LeaseID != claim.LeaseID) {
		return "", errors.New("capacity response did not identify the expected lease")
	}
	return reply.LeaseID, nil
}

// A slot keeps the original tuple until the ledger acknowledges release or
// takes ownership of reconciliation. A crash before or during poll must not
// replay the poll or release a lease whose assignment outcome is unknown.
type capacityRecord struct {
	Claim capacityClaim `json:"claim"`
	Next  string        `json:"next"`
}

type capacitySlot struct {
	client *capacityClient
	path   string
	index  int
	record capacityRecord
}

func (c *capacityClient) slot(index int) *capacitySlot {
	return &capacitySlot{
		client: c,
		path:   filepath.Join(c.directory, fmt.Sprintf("capacity-slot-%d.json", index)),
		index:  index,
	}
}

// removedSlots finds journals that no configured polling slot will claim.
func (c *capacityClient) removedSlots(configured int) ([]*capacitySlot, error) {
	entries, err := os.ReadDir(c.directory)
	if err != nil {
		return nil, fmt.Errorf("list capacity journals: %w", err)
	}
	var slots []*capacitySlot
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), "capacity-slot-")
		if !ok {
			continue
		}
		number, ok := strings.CutSuffix(suffix, ".json")
		if !ok {
			continue
		}
		index, err := strconv.Atoi(number)
		if err == nil && index >= configured && number == strconv.Itoa(index) {
			slots = append(slots, c.slot(index))
		}
	}
	return slots, nil
}

func (s *capacitySlot) load() error {
	if s.record.Claim.Nonce != "" {
		return nil
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var record capacityRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return fmt.Errorf("decode capacity journal: %w", err)
	}
	if record.Claim.Runner != s.client.runner || record.Claim.Slot != s.index || record.Claim.Nonce == "" || (record.Next != "release" && record.Next != "uncertain") {
		return errors.New("capacity journal does not match runner slot")
	}
	s.record = record
	return nil
}

func (s *capacitySlot) save() error {
	file, err := os.CreateTemp(s.client.directory, ".capacity-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	encodeErr := json.NewEncoder(file).Encode(s.record)
	if err := errors.Join(encodeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), s.path)
}

func (s *capacitySlot) clear() error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.record = capacityRecord{}
	return nil
}

func (s *capacitySlot) recover(ctx context.Context) error {
	if err := s.load(); err != nil || s.record.Claim.Nonce == "" {
		return err
	}
	return s.reconcile(ctx)
}

func (s *capacitySlot) claim(ctx context.Context) error {
	if err := s.recover(ctx); err != nil {
		return err
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	s.record = capacityRecord{
		Claim: capacityClaim{Runner: s.client.runner, Slot: s.index, Nonce: hex.EncodeToString(nonce[:])},
		Next:  "release",
	}
	if err := s.save(); err != nil {
		s.record = capacityRecord{}
		return err
	}
	lease, err := s.client.post(ctx, "claim", s.record.Claim)
	if errors.Is(err, errCapacityConflict) {
		if clearErr := s.clear(); clearErr != nil {
			return clearErr
		}
		return err
	}
	if err != nil {
		// No Machinist poll has happened, even if the claim reply was lost.
		// Reconcile the original nonce on the next iteration (or restart).
		return err
	}
	s.record.Claim.LeaseID = lease
	s.record.Next = "uncertain"
	if err := s.save(); err != nil {
		s.record.Next = "release"
		return err
	}
	return nil
}

func (s *capacitySlot) bind(ctx context.Context, runID string) error {
	s.record.Claim.RunID = runID
	saveErr := s.save()
	return errors.Join(saveErr, s.notify(ctx, "bind"))
}

func (s *capacitySlot) notify(ctx context.Context, operation string) error {
	_, err := s.client.post(ctx, operation, s.record.Claim)
	return err
}

func (s *capacitySlot) finish(ctx context.Context, operation string) error {
	s.record.Next = operation
	saveErr := s.save()
	return errors.Join(saveErr, s.reconcile(ctx))
}

func (s *capacitySlot) reconcile(ctx context.Context) error {
	if err := s.notify(ctx, s.record.Next); err != nil && !errors.Is(err, errCapacityConflict) {
		return err
	}
	return s.clear()
}

// A real no-work reply is 204. A malformed successful poll is ambiguous and
// must not be mistaken for 204 and release the lease.
type capacityPollResponse struct{ runner.RunRequest }

func (r *capacityPollResponse) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &r.RunRequest); err != nil {
		return err
	}
	if !runner.ValidRunID(r.RunID) {
		return errors.New("poll response does not contain a valid run ID")
	}
	return nil
}
