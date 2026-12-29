package posthog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/getlynk/lynk/internal/cli"
	"github.com/getlynk/lynk/internal/project"
	"github.com/getlynk/lynk/internal/settings"
)

func hogQL(sql string, fresh bool) map[string]any {
	refresh := "blocking"
	if fresh {
		refresh = "force_blocking"
	}
	return map[string]any{"query": map[string]string{"kind": "HogQLQuery", "query": sql}, "refresh": refresh}
}

func request(c *cli.Ctx) (string, map[string]any, error) {
	if c.Has("--sql") {
		if c.Has("endpoint") || c.Has("--var") {
			return "", nil, cli.Wrong{Text: "use --sql alone or give an endpoint and its variables"}
		}
		sql, e := input(c, "--sql", 10<<20)
		if e != nil {
			return "", nil, e
		}
		return "query/", hogQL(string(sql), c.Has("--fresh")), nil
	}
	name := c.Text("endpoint")
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return "", nil, cli.Wrong{Text: "give an endpoint name or --sql FILE|-"}
	}
	vars := map[string]any{}
	for _, arg := range c.All("--var") {
		k, v, ok := strings.Cut(arg, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return "", nil, cli.Wrong{Text: "use --var NAME=VALUE"}
		}
		if _, seen := vars[k]; seen {
			return "", nil, cli.Wrong{Text: "give each variable once"}
		}
		vars[k] = variable(v)
	}
	body := map[string]any{"variables": vars}
	if c.Has("--fresh") {
		body["refresh"] = "force"
	}
	return "endpoints/" + url.PathEscape(name) + "/run", body, nil
}

var number = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)

// variable gives a value the type that PostHog compares by: it takes "7" for a text, also where a number belongs.
func variable(s string) any {
	switch {
	case s == "true" || s == "false":
		return s == "true"
	case number.MatchString(s):
		// 1.10 is a version, not 1.1.
		if f, e := strconv.ParseFloat(s, 64); !strings.Contains(s, ".") || e == nil && strconv.FormatFloat(f, 'f', -1, 64) == s {
			return json.Number(s)
		}
	case strings.HasPrefix(s, `"`) || strings.HasPrefix(s, "["):
		var v any
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		if d.Decode(&v) == nil && d.Decode(new(any)) == io.EOF {
			return v
		}
	}
	return s
}

func query(c *cli.Ctx) error {
	path, body, e := request(c)
	if e != nil {
		return e
	}
	p, e := c.Node.Settings().PostHog(c.Text("name"))
	if e != nil {
		return e
	}
	a, e := run(c, p, path, body)
	if e != nil {
		return e
	}
	if c.JSON {
		c.Set("columns", a.Columns)
		c.Set("rows", a.Results)
	} else {
		for i, column := range a.Columns {
			a.Columns[i] = safeCell.Replace(column)
		}
		c.Say("%s", strings.Join(a.Columns, "\t"))
		for _, row := range a.Results {
			cells := make([]string, len(row))
			for i, cell := range row {
				if s, ok := cell.(string); ok {
					cells[i] = safeCell.Replace(s)
				} else {
					b, _ := json.Marshal(cell)
					cells[i] = string(b)
				}
			}
			c.Say("%s", strings.Join(cells, "\t"))
		}
	}
	if a.Stored {
		if a.StoredAt == "" {
			a.StoredAt = "an unknown time"
		}
		c.Set("stored_at", a.StoredAt)
		if c.Has("--fresh") {
			c.Note("PostHog keeps the result of this endpoint in a table. These numbers are from %s, also with --fresh.", safeCell.Replace(a.StoredAt))
		}
	}
	if a.HasMore || a.More {
		const note = "PostHog has more rows. Narrow the query to see the rest."
		c.Note("%s", note)
		c.Set("note", note)
		c.Attention()
	}
	return nil
}

var safeCell = strings.NewReplacer("\t", `\t`, "\r", `\r`, "\n", `\n`)

type answer struct {
	Columns []string `json:"columns"`
	Results [][]any  `json:"results"`
	HasMore bool     `json:"hasMore"`
	More    bool     `json:"has_more"`
	Error   any      `json:"error"`
	// An endpoint that PostHog materializes answers from a table, whatever the refresh.
	Stored   bool   `json:"endpoint_materialized"`
	StoredAt string `json:"endpoint_materialized_at"`
	Status   *struct {
		Complete bool `json:"complete"`
		Error    any  `json:"error"`
	} `json:"query_status"`
}

var client = http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func run(c *cli.Ctx, p settings.PostHog, path string, body map[string]any) (answer, error) {
	if e := check(p); e != nil {
		return answer{}, e
	}
	key, e := project.Secret(c, c.Node, "posthog/"+p.Name)
	if e != nil && !errors.Is(e, project.ErrNoSecret) {
		return answer{}, e
	}
	if !bearer.Match(key) {
		return answer{}, cli.Fix("posthog_key", "no usable PostHog key", "lynk posthog set "+p.Name+" --key-file -", true)
	}
	address := fmt.Sprintf("%s/api/projects/%d/%s", strings.TrimSuffix(p.Host, "/"), p.Project, path)
	b, e := json.Marshal(body)
	if e != nil {
		return answer{}, errors.New("check the PostHog query and variables")
	}
	req, e := http.NewRequestWithContext(c, http.MethodPost, address, bytes.NewReader(b))
	if e != nil {
		return answer{}, errors.New("check the PostHog host")
	}
	req.Header.Set("Authorization", "Bearer "+string(key))
	req.Header.Set("Content-Type", "application/json")
	res, e := client.Do(req)
	if e != nil {
		return answer{}, errors.New("cannot reach PostHog. Check the host and network, then try again")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return decode(res.Body, key)
	case http.StatusBadRequest:
		return answer{}, fmt.Errorf("PostHog cannot run this query: %s", reason(res.Body, key))
	case 401, 403:
		return answer{}, cli.Fix("posthog_key", "PostHog refused access. Check endpoint:read and query:read before replacing the key", "lynk posthog set "+p.Name+" --key-file -", true)
	case 404:
		return answer{}, errors.New("check the PostHog host, project ID and endpoint name")
	case 429:
		retry := res.Header.Get("Retry-After")
		if n, e := strconv.ParseUint(retry, 10, 32); e == nil {
			return answer{}, &cli.Problem{Code: "rate_limit", Later: true, Text: fmt.Sprintf("PostHog rate limit reached. Try again in %d seconds", n)}
		}
		if t, e := http.ParseTime(retry); e == nil {
			return answer{}, &cli.Problem{Code: "rate_limit", Later: true, Text: fmt.Sprintf("PostHog rate limit reached. Try again at %s", t.UTC().Format(time.RFC3339))}
		}
		return answer{}, &cli.Problem{Code: "rate_limit", Later: true, Text: "PostHog rate limit reached. Try again in a minute"}
	}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return answer{}, errors.New("PostHog redirected the request. Set the correct HTTPS host")
	}
	return answer{}, fmt.Errorf("PostHog returned HTTP %d. Check the query or try again later", res.StatusCode)
}

// reason is what PostHog says is wrong with a query: without it nobody can correct one.
func reason(body io.Reader, key []byte) string {
	var a struct {
		Detail string `json:"detail"`
	}
	if json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&a) != nil || a.Detail == "" || strings.Contains(a.Detail, string(key)) {
		return "check it and its variables"
	}
	text := []rune(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, a.Detail))
	return string(text[:min(len(text), 400)])
}

func decode(body io.Reader, key []byte) (answer, error) {
	const limit = 10 << 20
	b, e := io.ReadAll(io.LimitReader(body, limit+1))
	if e != nil || len(b) > limit {
		return answer{}, errors.New("cannot read the PostHog answer. Request less than 10 MB and try again")
	}
	var a answer
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	bad := errors.New("PostHog did not return a complete table. Use SQL or an SQL endpoint, not an insight, and check the variables")
	if d.Decode(&a) != nil || d.Decode(new(any)) != io.EOF || a.Columns == nil || a.Results == nil ||
		a.Error != nil && a.Error != false || a.Status != nil && (!a.Status.Complete || a.Status.Error != nil && a.Status.Error != false) {
		return answer{}, bad
	}
	for _, row := range a.Results {
		if row == nil || len(row) != len(a.Columns) {
			return answer{}, bad
		}
	}
	// Refuse even a successful response if the server echoed the credential.
	visible, e := json.Marshal([]any{a.Columns, a.Results})
	if e != nil || bytes.Contains(visible, key) {
		return answer{}, bad
	}
	return a, nil
}
