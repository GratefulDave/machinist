package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/owainlewis/machinist/internal/githubauth"
)

type ciPolicy struct {
	appID int64
	name  string
}

// readCIPolicy reads one atomic file snapshot. Every entry must be valid: a
// broken or partial policy cannot silently turn an enrolled repo unmanaged.
func readCIPolicy(path, repository string) (ciPolicy, error) {
	if path == "" {
		return ciPolicy{}, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return ciPolicy{}, fmt.Errorf("github.ci_policy_file: %w", err)
	}
	defer file.Close()
	policy, err := decodeCIPolicy(json.NewDecoder(file), strings.ToLower(repository))
	if err != nil {
		return ciPolicy{}, fmt.Errorf("github.ci_policy_file %q: %w", path, err)
	}
	return policy, nil
}

func decodeCIPolicy(dec *json.Decoder, repository string) (ciPolicy, error) {
	var policy ciPolicy
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return policy, errors.New("expected a JSON object keyed by lowercase owner/repo")
	}
	seen := make(map[string]struct{})
	for dec.More() {
		key, err := dec.Token()
		repo, ok := key.(string)
		if err != nil || !ok || repo != strings.ToLower(repo) || !githubauth.ValidRepositoryName(repo) {
			return ciPolicy{}, errors.New("expected a lowercase owner/repo key")
		}
		if _, duplicate := seen[repo]; duplicate {
			return ciPolicy{}, fmt.Errorf("duplicate repository %q", repo)
		}
		seen[repo] = struct{}{}
		entry, err := decodeCIEntry(dec)
		if err != nil {
			return ciPolicy{}, fmt.Errorf("repository %q: %w", repo, err)
		}
		if repo == repository {
			policy = entry
		}
	}
	if _, err := dec.Token(); err != nil {
		return ciPolicy{}, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return ciPolicy{}, errors.New("unexpected content after CI policy object")
	}
	return policy, nil
}

func decodeCIEntry(dec *json.Decoder) (ciPolicy, error) {
	var entry ciPolicy
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return entry, errors.New("expected an object with app_id and check_name")
	}
	for dec.More() {
		field, err := dec.Token()
		if err != nil {
			return entry, err
		}
		switch {
		case field == "app_id" && entry.appID == 0:
			if err := dec.Decode(&entry.appID); err != nil || entry.appID <= 0 {
				return entry, errors.New("app_id must be a positive integer")
			}
		case field == "check_name" && entry.name == "":
			if err := dec.Decode(&entry.name); err != nil || entry.name == "" || entry.name != strings.TrimSpace(entry.name) {
				return entry, errors.New("check_name must be a nonempty check name")
			}
		default:
			return entry, fmt.Errorf("unexpected or duplicate field %q", field)
		}
	}
	if _, err := dec.Token(); err != nil {
		return entry, err
	}
	if entry.appID == 0 || entry.name == "" {
		return entry, errors.New("app_id and check_name are required")
	}
	return entry, nil
}
