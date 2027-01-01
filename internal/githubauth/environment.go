package githubauth

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func validRepository(repository string) bool {
	if !repositoryPattern.MatchString(repository) {
		return false
	}
	for _, part := range strings.Split(repository, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func validToken(token string) bool {
	return token != "" && !strings.ContainsAny(token, "\r\n\x00")
}

// GitHubEnvironment supplies process-scoped credentials for the primary repository.
func GitHubEnvironment(token, repository string) ([]string, error) {
	if !validToken(token) {
		return nil, fmt.Errorf("GitHub credentials require a token and owner/repository")
	}
	return GitHubEnvironmentWithReads(token, repository, nil)
}

// GitHubEnvironmentWithReads supplies credentials only for the specified GitHub paths.
// A missing primary token allows read-only dependency credentials in a sandbox.
func GitHubEnvironmentWithReads(token, repository string, readTokens map[string]string) ([]string, error) {
	if !repositoryPattern.MatchString(repository) || (token != "" && !validToken(token)) || (token == "" && len(readTokens) == 0) {
		return nil, fmt.Errorf("GitHub credentials require a token and owner/repository")
	}
	if !validRepository(repository) {
		return nil, fmt.Errorf("invalid GitHub repository")
	}
	repositories := make([]string, 0, len(readTokens))
	paths := map[string]bool{}
	primary := strings.ToLower(repository)
	paths[primary], paths[primary+".git"] = true, true
	for repo, readToken := range readTokens {
		if !validRepository(repo) || repo != strings.ToLower(repo) || !validToken(readToken) || paths[repo] || paths[repo+".git"] {
			return nil, fmt.Errorf("invalid GitHub read credentials")
		}
		paths[repo], paths[repo+".git"] = true, true
		repositories = append(repositories, repo)
	}
	sort.Strings(repositories)
	// Repository names are validated above before being inserted into shell code;
	// tokens are carried only in environment variables, never in the helper.
	helper := `!f() { test "$1" = get || exit 0; protocol= host= path=; while IFS= read -r line; do case "$line" in protocol=*) protocol=${line#protocol=} ;; host=*) host=${line#host=} ;; path=*) path=${line#path=} ;; esac; done; test "$protocol" = https && test "$host" = github.com || exit 1; `
	helper += `if { test "$path" = "$MACHINIST_GITHUB_REPOSITORY" || test "$path" = "$MACHINIST_GITHUB_REPOSITORY.git"; } && test -n "$GH_TOKEN"; then printf 'username=x-access-token\npassword=%s\n' "$GH_TOKEN"; return; fi; path=$(printf '%s' "$path" | LC_ALL=C tr 'A-Z' 'a-z'); `
	env := []string{"GH_TOKEN=" + token, "GITHUB_TOKEN=" + token, "GH_HOST=github.com", "MACHINIST_GITHUB_REPOSITORY=" + repository, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS="}
	for i, repo := range repositories {
		name := "MACHINIST_GITHUB_READ_" + strconv.Itoa(i)
		helper += fmt.Sprintf(`if { test "$path" = '%s' || test "$path" = '%s.git'; }; then printf 'username=x-access-token\npassword=%%s\n' "$%s"; return; fi; `, repo, repo, name)
		env = append(env, name+"="+readTokens[repo])
	}
	helper += `exit 1; }; f`
	settings := [][2]string{
		{"credential.helper", ""}, {"credential.helper", helper}, {"credential.https://github.com.helper", ""}, {"credential.https://github.com.helper", helper}, {"credential.useHttpPath", "true"},
		{"http.extraHeader", ""}, {"http.https://github.com/.extraHeader", ""},
		{"url.https://github.com/.insteadOf", "git@github.com:"},
		{"url.https://github.com/.insteadOf", "ssh://git@github.com/"},
	}
	env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(len(settings)))
	for i, pair := range settings {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, pair[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, pair[1]))
	}
	return env, nil
}
