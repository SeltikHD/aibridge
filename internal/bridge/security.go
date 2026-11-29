package bridge

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

func SafePath(name string) error {
	if name == "" || !utf8.ValidString(name) || len(name) > 4096 || strings.ContainsAny(name, "\\:\x00\r\n\t") || path.IsAbs(name) || path.Clean(name) != name {
		return fmt.Errorf("unsafe path %q", name)
	}
	for _, part := range strings.Split(name, "/") {
		lower := strings.ToLower(part)
		gitAlias := strings.Map(func(char rune) rune {
			if unicode.Is(unicode.Cf, char) {
				return -1
			}
			return char
		}, lower)
		if gitAlias == ".git" {
			return fmt.Errorf("unsafe Git directory alias %q", name)
		}
		if part == "." || part == ".." || lower == ".git" || strings.HasPrefix(lower, ".git~") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return fmt.Errorf("unsafe path %q", name)
		}
		base := strings.ToUpper(strings.Split(part, ".")[0])
		if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || regexp.MustCompile(`^(COM|LPT)[1-9]$`).MatchString(base) {
			return fmt.Errorf("nonportable path %q", name)
		}
		for _, char := range part {
			if unicode.IsControl(char) || strings.ContainsRune(`<>"|?*`, char) {
				return fmt.Errorf("nonportable path %q", name)
			}
		}
	}
	return nil
}

func reserved(name string) bool {
	for _, file := range []string{"manifest.json", "AIBRIDGE_INSTRUCTIONS.md", "AIBRIDGE_TREE.txt", "AIBRIDGE_GIT.json", "AIBRIDGE_UPDATE_INSTRUCTIONS.md"} {
		if strings.EqualFold(name, file) {
			return true
		}
	}
	return false
}

func safeDiskPath(root, name string) (string, error) {
	if err := SafePath(name); err != nil {
		return "", err
	}
	current := root
	parts := strings.Split(name, "/")
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing symlink path %s", name)
		}
		if index < len(parts)-1 && !info.IsDir() {
			return "", fmt.Errorf("parent is not a directory: %s", name)
		}
	}
	return current, nil
}

func match(pattern, name string) (bool, error) {
	pattern = strings.TrimPrefix(pattern, "/")
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	var expression strings.Builder
	if !strings.Contains(pattern, "/") {
		expression.WriteString(`(^|/)`)
	} else {
		expression.WriteString(`^`)
	}
	for index := 0; index < len(pattern); index++ {
		switch pattern[index] {
		case '*':
			if index+1 < len(pattern) && pattern[index+1] == '*' {
				index++
				if index+1 < len(pattern) && pattern[index+1] == '/' {
					index++
					expression.WriteString(`(?:.*/)?`)
				} else {
					expression.WriteString(`.*`)
				}
			} else {
				expression.WriteString(`[^/]*`)
			}
		case '?':
			expression.WriteString(`[^/]`)
		default:
			expression.WriteString(regexp.QuoteMeta(string(pattern[index])))
		}
	}
	expression.WriteString(`$`)
	compiled, err := regexp.Compile(expression.String())
	if err != nil {
		return false, err
	}
	return compiled.MatchString(name), nil
}

var credentials = regexp.MustCompile(`(?i)(-----BEGIN (?:RSA |EC |OPENSSH |DSA |ENCRYPTED )?PRIVATE KEY-----|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9_-]{20,}|(?:api[_-]?key|access[_-]?token|client[_-]?secret|password)\s*[=:]\s*["']?[A-Za-z0-9_+/=-]{16,})`)

func SecretReason(name string, data []byte) string {
	base := strings.ToLower(path.Base(name))
	lower := strings.ToLower(name)
	if base == ".env" || strings.HasPrefix(base, ".env.") || base == "id_rsa" || base == "id_ed25519" || strings.HasSuffix(base, ".p12") || strings.HasSuffix(base, ".pfx") || strings.HasSuffix(base, ".key") || strings.Contains(lower, ".aws/credentials") || strings.Contains(lower, ".ssh/") || base == "credentials.json" {
		return "sensitive filename"
	}
	if credentials.Match(data) {
		return "possible embedded credential/private key"
	}
	return ""
}

func SecurityWarnings(name, mode string) []string {
	var warnings []string
	lower := strings.ToLower(name)
	base := path.Base(lower)
	if mode == "100755" || strings.HasSuffix(lower, ".sh") || strings.HasSuffix(lower, ".ps1") || strings.HasSuffix(lower, ".bat") {
		warnings = append(warnings, "executable/script")
	}
	if strings.HasPrefix(lower, ".github/") || strings.HasPrefix(base, ".git") || base == ConfigName || base == ".aibridgeignore" {
		warnings = append(warnings, "workflow/Git/bridge configuration")
	}
	for _, manifest := range []string{"go.mod", "go.sum", "package.json", "package-lock.json", "cargo.toml", "cargo.lock", "requirements.txt", "pyproject.toml", "makefile", "dockerfile"} {
		if base == manifest {
			warnings = append(warnings, "dependency/build configuration")
		}
	}
	return warnings
}
