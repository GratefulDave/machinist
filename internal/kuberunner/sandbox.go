// Package kuberunner runs the steps of one job per Kubernetes Job.
package kuberunner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/owainlewis/machinist/internal/runner"
)

const (
	MaxLog = 10 << 20
	// maxRequest bounds request.json sent to the init container: 4 MiB of
	// factory files plus a 4 MiB raw checkpoint (~5.33 MiB base64 in JSON) and
	// headroom, safely below agentrunner.Client's 32 MiB response cap.
	maxRequest       = 16 << 20
	maxTokenExchange = 1 << 20
)

// SourceDirectory holds the workspace. The emptyDir mount above it is
// root-owned, so the non-root init container creates this child.
const SourceDirectory = "/source/repository"

// Receive stores the run request sent on stdin. The connector sends it to the
// init container without the run's GitHub token.
func Receive(input io.Reader, directory string) error {
	body, err := io.ReadAll(io.LimitReader(input, maxRequest+1))
	if err != nil {
		return err
	}
	if len(body) > maxRequest || !json.Valid(body) {
		return errors.New("invalid sandbox request")
	}
	file, err := os.OpenFile(filepath.Join(directory, "request.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(body)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "ready"), []byte("ready"), 0o600)
}

// tokenFile holds the run's GitHub token, which the connector sends to the
// agent container once it starts. Empty means the Secret's GH_TOKEN applies.
const tokenFile = "token"

type tokenEnvelope struct {
	Token      string            `json:"token"`
	ReadTokens map[string]string `json:"read_tokens,omitempty"`
}

// ReceiveToken stores the run's GitHub token sent on stdin. Retries replace
// the token until it is consumed, and are ignored thereafter.
func ReceiveToken(input io.Reader, directory string) error {
	body, err := io.ReadAll(io.LimitReader(input, maxTokenExchange+1))
	if err != nil {
		return err
	}
	if len(body) > maxTokenExchange || (len(body) > 4096 && body[0] != '{') {
		return errors.New("invalid sandbox token")
	}
	lock, err := lockTokenExchange(context.Background(), directory)
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := os.Stat(filepath.Join(directory, ".token-consumed")); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	temporary, err := os.CreateTemp(directory, ".token-*")
	if err != nil {
		return err
	}
	_, writeErr := temporary.Write(body)
	if err := errors.Join(writeErr, temporary.Close()); err != nil {
		return errors.Join(err, os.Remove(temporary.Name()))
	}
	if err := os.Rename(temporary.Name(), filepath.Join(directory, tokenFile)); err != nil {
		return errors.Join(err, os.Remove(temporary.Name()))
	}
	return nil
}

// readToken waits for the run's GitHub token and removes it from the exchange
// volume, which outlives the steps.
func readToken(ctx context.Context, exchange string) (string, error) {
	path := filepath.Join(exchange, tokenFile)
	for {
		lock, err := lockTokenExchange(ctx, exchange)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(filepath.Join(exchange, ".token-consumed")); err == nil {
			_ = lock.Close()
			return "", errors.New("sandbox token already consumed")
		} else if !os.IsNotExist(err) {
			_ = lock.Close()
			return "", err
		}
		_, err = os.Stat(path)
		if os.IsNotExist(err) {
			_ = lock.Close()
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(200 * time.Millisecond):
				continue
			}
		}
		if err != nil {
			_ = lock.Close()
			return "", err
		}
		marker, err := os.OpenFile(filepath.Join(exchange, ".token-consumed"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return "", errors.Join(err, os.Remove(path), lock.Close())
		}
		if err := marker.Close(); err != nil {
			return "", errors.Join(err, os.Remove(path), lock.Close())
		}
		file, err := os.Open(path)
		if err != nil {
			return "", errors.Join(err, os.Remove(path), lock.Close())
		}
		body, readErr := io.ReadAll(file)
		err = errors.Join(readErr, file.Close(), os.Remove(path), lock.Close())
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(body)), nil
	}
}

// lockTokenExchange serializes token delivery and consumption across processes.
func lockTokenExchange(ctx context.Context, exchange string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(exchange, ".token-lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = lock.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = lock.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func waitFile(ctx context.Context, path string) error {
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Prepare runs in the init container, which holds no credentials. It proves the
// network is locked down before the agent container receives the Secret and
// the run's GitHub token.
func Prepare(ctx context.Context, exchange, source string) error {
	if err := waitFile(ctx, filepath.Join(exchange, "ready")); err != nil {
		return err
	}
	if err := ProbeNetwork(ctx); err != nil {
		return err
	}
	return os.MkdirAll(source, 0o700)
}

func readRequest(exchange string) (runner.RunRequest, error) {
	var request runner.RunRequest
	file, err := os.Open(filepath.Join(exchange, "request.json"))
	if err != nil {
		return request, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return request, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRequest {
		return request, errors.New("invalid sandbox request")
	}
	body, err := io.ReadAll(io.LimitReader(file, maxRequest+1))
	if err != nil {
		return request, err
	}
	if len(body) > maxRequest {
		return request, errors.New("invalid sandbox request")
	}
	err = json.Unmarshal(body, &request)
	return request, err
}

func writeFileAtomic(path string, body []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// stepEnvironment is the Pod's environment, less what the workspace sets
// itself. Every variable of the Secret reaches the steps.
func stepEnvironment(environ []string) []string {
	skip := []string{"HOME", "GH_TOKEN", "GITHUB_TOKEN"}
	kept := []string{}
next:
	for _, entry := range runner.SanitizedEnvironment(environ) {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "KUBERNETES_") {
			continue
		}
		for _, unwanted := range skip {
			if name == unwanted {
				continue next
			}
		}
		kept = append(kept, entry)
	}
	return kept
}

// Sandbox runs in the agent container. It writes the result and then stays
// alive until the connector has read it and deletes the Job.
func Sandbox(ctx context.Context, exchange, root, home string) error {
	request, err := readRequest(exchange)
	if err != nil {
		return err
	}
	wire, err := readToken(ctx, exchange)
	if err != nil {
		return err
	}
	credentials, err := decodeCredentials(wire)
	if err != nil {
		return err
	}
	request.GitHubToken = credentials.Token
	request.GitHubReadTokens = credentials.ReadTokens
	body, err := json.Marshal(runRequest(ctx, request, exchange, root, home))
	if err != nil {
		return err
	}
	if err = writeFileAtomic(filepath.Join(exchange, "result.json"), body); err != nil {
		return err
	}
	if err = writeFileAtomic(filepath.Join(exchange, "done"), []byte("done")); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func decodeCredentials(wire string) (tokenEnvelope, error) {
	if !strings.HasPrefix(wire, "{") {
		return tokenEnvelope{Token: wire}, nil
	}
	var credentials tokenEnvelope
	if err := json.Unmarshal([]byte(wire), &credentials); err != nil {
		return tokenEnvelope{}, errors.New("invalid sandbox credentials")
	}
	return credentials, nil
}

func runRequest(ctx context.Context, request runner.RunRequest, exchange, root, home string) runner.RunResult {
	failure := func(err error) runner.RunResult {
		state := runner.StateFailed
		if ctx.Err() != nil {
			state = runner.StateCancelled
		}
		return runner.RunResult{State: state, Error: err.Error()}
	}
	token, err := runner.RunToken(request, os.Getenv("GH_TOKEN"))
	if err != nil {
		return failure(err)
	}
	workspace, err := runner.PrepareWorkspace(runner.WorkspaceOptions{
		Request:     request,
		Root:        root,
		GitHubToken: token,
		Environment: stepEnvironment(os.Environ()),
		Home:        home,
	})
	if err != nil {
		return failure(err)
	}
	return runner.RunSteps(ctx, request, workspace, filepath.Join(exchange, "runtime"))
}

var errOutputLimit = errors.New("sandbox output limit exceeded")

type limitedWriter struct {
	writer    io.Writer
	remaining int
	exceeded  bool
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.exceeded || len(p) > w.remaining {
		w.exceeded = true
		return 0, errOutputLimit
	}
	n, e := w.writer.Write(p)
	w.remaining -= n
	return n, e
}
