package t3

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/getlynk/lynk/internal/node"
)

func SendForOutput(ctx context.Context, n *node.Node, id, prompt, schema string) (string, error) {
	b, err := run(ctx, n, prompt, "thread", "send", "--json", "--output-schema", schema, id, "-")
	if err != nil {
		return "", err
	}
	var x struct{ ThreadID, RunID string }
	if json.Unmarshal(b, &x) != nil || x.ThreadID != id || x.RunID == "" {
		return "", ErrChanged
	}
	return x.RunID, nil
}

func Settle(ctx context.Context, n *node.Node, id string) error {
	_, err := run(ctx, n, "", "thread", "settle", id)
	return err
}

// Output returns the submitted value for this run only. Neither the latest
// message nor the latest run is evidence of what this particular turn returned.
func Output(ctx context.Context, n *node.Node, thread, run string) (status string, answer json.RawMessage, err error) {
	err = read(ctx, n, map[string]string{runs: "thread_id,run_id,status,payload_json"},
		`SELECT status, json_extract(payload_json,'$.output') FROM orchestration_v2_projection_runs WHERE thread_id=? AND run_id=?`,
		func(r *sql.Rows) error {
			var raw sql.NullString
			if err := r.Scan(&status, &raw); err != nil {
				return err
			}
			if raw.Valid {
				var output struct{ Value json.RawMessage }
				if err := json.Unmarshal([]byte(raw.String), &output); err != nil {
					return err
				}
				answer = output.Value
			}
			return nil
		}, thread, run)
	return
}

// A text follow-up may only resume its original Claude session at the locked desk.
func AtDesk(ctx context.Context, n *node.Node, id, dir string) bool {
	ok := false
	err := read(ctx, n, map[string]string{threads: "thread_id,project_id,payload_json,deleted_at", runs: "thread_id,provider_instance_id,ordinal", "projection_projects": "project_id,workspace_root,deleted_at"},
		`SELECT r.provider_instance_id FROM orchestration_v2_projection_threads t
 JOIN projection_projects p USING(project_id) JOIN orchestration_v2_projection_runs r USING(thread_id)
 WHERE t.thread_id=? AND t.deleted_at IS NULL AND p.deleted_at IS NULL AND p.workspace_root=?
 AND json_extract(t.payload_json,'$.worktreePath') IS NULL ORDER BY r.ordinal DESC LIMIT 1`, func(r *sql.Rows) error {
			var provider string
			if err := r.Scan(&provider); err != nil {
				return err
			}
			ok = provider == "claudeAgent"
			return nil
		}, id, dir)
	return ok && err == nil
}
