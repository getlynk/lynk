package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	assignment  = regexp.MustCompile(`^[ \t]*(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_.-]*)[ \t]*=[ \t]*`)
	validKey    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
	unsafeKey   = regexp.MustCompile(`(?i)^(NODE_OPTIONS|BASH_ENV|ENV|PATH|HOME|SHELL|PYTHON(PATH|STARTUP|HOME)|PERL5?(OPT|LIB)|RUBY(OPT|LIB)|(LD|DYLD|GIT|SSH|npm_config|PIP|UV|CARGO|GRADLE|MAVEN|DOCKER)_.*|(JAVA_TOOL|_JAVA|JDK_JAVA)_OPTIONS|EDITOR|VISUAL|PAGER|BROWSER|IFS|PS4|ZDOTDIR|PROMPT_COMMAND|GOFLAGS|GOPROXY|(HTTPS?|ALL|NO|FTP)_PROXY|NODE_(TLS_.*|EXTRA_CA_CERTS|PATH)|(SSL_CERT|CURL_CA|REQUESTS_CA)_.*|(ANTHROPIC|OPENAI)_(BASE_URL|API_BASE))$`)
	secretFile  = regexp.MustCompile(`(?i)(^|/)(\.?secrets/[^/]+|[^/]+\.(pem|key|p8|p12|pfx|jks|keystore|crt|cer|mobileprovision)|google-services\.json|GoogleService-Info\.plist|[^/]*(credentials|service[-_]account)[^/]*\.json)$`)
	placeholder = regexp.MustCompile(`(?i)^(|x{3,}.*|<.*>|your[-_ ].*|change[-_ ]?me.*|replace[-_ ]?me.*|todo|example|\.\.\.|\$\{.*\})$`)
	errPrivate  = errors.New("use a regular file ignored by Git, without symlinks")
	errSyntax   = errors.New("cannot safely edit this env file. Check its quotes")
)

func envName(file string) bool {
	b := filepath.Base(file)
	return b == ".env" || strings.HasPrefix(b, ".env.") || strings.HasSuffix(b, ".env") || b == ".dev.vars"
}

func validItem(file, key string) bool {
	return relative(file) && (key == "" && secretFile.MatchString(file) || envName(file) && validKey.MatchString(key) && !unsafeKey.MatchString(key))
}

func private(ctx context.Context, root, file string) bool {
	if !relative(file) {
		return false
	}
	p := root
	for _, part := range strings.Split(file, "/") {
		p = filepath.Join(p, part)
		st, e := os.Lstat(p)
		if os.IsNotExist(e) {
			break
		}
		if e != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() && !st.Mode().IsRegular() {
			return false
		}
	}
	_, e := git(ctx, root, "check-ignore", "-q", "--", file)
	return e == nil
}

type field struct {
	key        string
	start, end int
}

func parse(s string) ([]field, error) {
	var out []field
	for pos := 0; pos < len(s); {
		line, _, _ := strings.Cut(s[pos:], "\n")
		end := pos + len(line)
		m := assignment.FindStringSubmatchIndex(line)
		if m == nil {
			pos = end + 1
			continue
		}
		start := pos + m[1]
		i := start
		if i < end && strings.ContainsRune("'\x60\"", rune(s[i])) {
			q := s[i]
			i++
			for i < len(s) && s[i] != q {
				if q == '"' && s[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(s) {
				return nil, errSyntax
			}
			i++
			rest, _, _ := strings.Cut(s[i:], "\n")
			end = i + len(rest)
			if r := strings.TrimSpace(rest); r != "" && !strings.HasPrefix(r, "#") {
				return nil, errSyntax
			}
		} else {
			for i < end && !(s[i] == '#' && (i == start || s[i-1] == ' ' || s[i-1] == '\t')) {
				i++
			}
			i = start + len(strings.TrimRight(s[start:i], " \t\r"))
		}
		out = append(out, field{s[pos+m[2] : pos+m[3]], start, i})
		pos = end + 1
	}
	return out, nil
}

func value(raw string) string {
	if len(raw) < 2 || !strings.ContainsRune("'\x60\"", rune(raw[0])) || raw[0] != raw[len(raw)-1] {
		return raw
	}
	s := strings.ReplaceAll(raw[1:len(raw)-1], "\r\n", "\n")
	if raw[0] == '"' {
		return strings.NewReplacer(`\n`, "\n", `\r`, "\r", `\t`, "\t", `\\`, "\\", `\"`, "\"", `\$`, "$").Replace(s)
	}
	return s
}

func quote(s string) string {
	if !strings.ContainsAny(s, " \n\t\r#'\x60\"$\\") {
		return s
	}
	if !strings.Contains(s, "'") {
		return "'" + s + "'"
	}
	return "\"" + strings.NewReplacer("\\", `\\`, "\"", `\"`, "\n", `\n`, "\r", `\r`, "$", `\$`).Replace(s) + "\""
}

func values(s string) (map[string]string, error) {
	items, e := parse(s)
	out := map[string]string{}
	for _, f := range items {
		out[f.key] = s[f.start:f.end]
	}
	return out, e
}

func update(s string, changes map[string]string) (string, error) {
	fields, e := parse(s)
	if e != nil {
		return "", e
	}
	seen := map[string]bool{}
	nl := "\n"
	if strings.Contains(s, "\r\n") {
		nl = "\r\n"
	}
	for _, f := range slices.Backward(fields) {
		if raw, ok := changes[f.key]; ok {
			seen[f.key] = true
			if f.end < len(s) && s[f.end] == '#' {
				raw += " "
			}
			s = s[:f.start] + raw + s[f.end:]
		}
	}
	var keys []string
	for k := range changes {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		if s != "" && !strings.HasSuffix(s, "\n") {
			s += nl
		}
		s += k + "=" + changes[k] + nl
	}
	check, e := values(s)
	if e != nil {
		return "", e
	}
	for k, v := range changes {
		if got, ok := check[k]; !ok || got != v {
			return "", errSyntax
		}
	}
	return s, nil
}
