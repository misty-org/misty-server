package db

import (
	"net/url"
	"regexp"
	"strings"
)

const (
	maxRepositoryURLBytes    = 2048
	maxRepositoryBranchBytes = 255
)

var (
	repositoryScpPattern  = regexp.MustCompile(`^(?:([A-Za-z0-9._~-]+)@)?([A-Za-z0-9][A-Za-z0-9.-]*):(.+)$`)
	repositoryUserPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	repositoryHostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
)

type repositoryRemote struct {
	host string
	path string
}

func plainRepositoryText(value string, most int) bool {
	if value == "" || len(value) > most || strings.HasPrefix(value, "-") || strings.Contains(value, "::") {
		return false
	}
	for _, r := range value {
		if r <= ' ' || r == 0x7f || r == '\\' || r == '%' {
			return false
		}
	}
	return true
}

func parseRepositoryURL(raw string) (repositoryRemote, bool) {
	if !plainRepositoryText(raw, maxRepositoryURLBytes) {
		return repositoryRemote{}, false
	}
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Opaque != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" ||
			strings.Contains(raw, "#") {
			return repositoryRemote{}, false
		}
		switch strings.ToLower(parsed.Scheme) {
		case "https":
			if parsed.User != nil {
				return repositoryRemote{}, false
			}
		case "ssh":
			if parsed.User != nil {
				if _, hasPassword := parsed.User.Password(); hasPassword || !repositoryUserPattern.MatchString(parsed.User.Username()) {
					return repositoryRemote{}, false
				}
			}
		default:
			return repositoryRemote{}, false
		}
		host := parsed.Hostname()
		if !repositoryHost(host) || strings.Contains(parsed.Host, "@") {
			return repositoryRemote{}, false
		}
		path := strings.Trim(parsed.Path, "/")
		if path == "" || strings.HasPrefix(path, "-") {
			return repositoryRemote{}, false
		}
		return repositoryRemote{host: strings.ToLower(host), path: path}, true
	}
	match := repositoryScpPattern.FindStringSubmatch(raw)
	if match == nil || len(match[2]) < 2 || !repositoryHost(match[2]) {
		return repositoryRemote{}, false
	}
	path := strings.TrimPrefix(strings.Trim(match[3], "/"), "~/")
	if path == "" || strings.HasPrefix(path, "-") || strings.HasPrefix(match[3], ":") {
		return repositoryRemote{}, false
	}
	return repositoryRemote{host: strings.ToLower(match[2]), path: path}, true
}

func repositoryHost(host string) bool {
	return host != "" && len(host) <= 253 && !strings.HasPrefix(host, "-") && !strings.HasPrefix(host, ".") &&
		repositoryHostPattern.MatchString(host)
}

func NormalizeRepositoryURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if _, ok := parseRepositoryURL(raw); !ok {
		return "", ErrSpaceInvalid
	}
	return raw, nil
}

func NormalizeRepositoryBranch(raw string) (string, error) {
	branch := strings.TrimSpace(raw)
	if branch == "" {
		return "", nil
	}
	fine := plainRepositoryText(branch, maxRepositoryBranchBytes) &&
		!strings.ContainsAny(branch, "~^:?*[") && !strings.Contains(branch, "..") && !strings.Contains(branch, "@{") &&
		!strings.Contains(branch, "//") && !strings.HasPrefix(branch, "/") && !strings.HasSuffix(branch, "/") &&
		!strings.HasSuffix(branch, ".") && !strings.HasSuffix(branch, ".lock") && branch != "@"
	for _, part := range strings.Split(branch, "/") {
		fine = fine && !strings.HasPrefix(part, ".")
	}
	if !fine {
		return "", ErrSpaceInvalid
	}
	return branch, nil
}
