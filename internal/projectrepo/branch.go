package projectrepo

import "strings"

const (
	MainBranch     = "main"
	MaxBranchBytes = 200
)

func ValidUsername(value string) bool {
	if len(value) < 3 || len(value) > 30 {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

func ValidBranchName(name string) bool {
	if name == MainBranch {
		return true
	}
	if len(name) == 0 || len(name) > MaxBranchBytes {
		return false
	}
	owner, rest, ok := strings.Cut(name, "/")
	if !ok || !ValidUsername(owner) || rest == "" {
		return false
	}
	for _, part := range strings.Split(rest, "/") {
		if part == "" || part[0] == '.' || part[0] == '-' || strings.HasSuffix(part, ".lock") || strings.HasSuffix(part, ".") {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
				return false
			}
		}
		if strings.Contains(part, "..") {
			return false
		}
	}
	return true
}

func BranchOwner(name string) string {
	if name == MainBranch {
		return ""
	}
	owner, _, _ := strings.Cut(name, "/")
	return owner
}
