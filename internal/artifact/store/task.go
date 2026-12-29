package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/getlynk/lynk/internal/settings"
)

// TaskInfo is safe to put in a look. Messages, answers and even the caller's
// suggested title stay out of it.
type TaskInfo struct {
	Task    string    `json:"task"`
	Site    string    `json:"site,omitempty"`
	Key     string    `json:"key"`
	By      string    `json:"by"`
	Machine string    `json:"machine,omitempty"`
	Thread  string    `json:"thread,omitempty"`
	Link    string    `json:"link,omitempty"`
	Status  string    `json:"status"`
	Problem string    `json:"problem,omitempty"`
	Made    time.Time `json:"made"`
	Ended   time.Time `json:"ended,omitzero"`
}

// TaskAttempt travels to the starting machine and back. It carries no private input.
type TaskAttempt struct {
	TaskInfo
	ID, Scope, Parent, Run, Kind, Project, Model string
	Dispatched                                   bool
	Deadline                                     time.Time
}

type TaskInput struct {
	Spec             settings.Task
	Say, Data, Title string
}

type TaskRun struct {
	TaskAttempt
	Input  TaskInput
	Answer json.RawMessage
}

func scanTask(row interface{ Scan(...any) error }) (a TaskRun, err error) {
	var record string
	var input, answer sql.NullString
	err = row.Scan(&record, &input, &answer)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(record), &a.TaskAttempt)
	}
	if err == nil && input.Valid {
		err = json.Unmarshal([]byte(input.String), &a.Input)
	}
	if answer.Valid {
		a.Answer = json.RawMessage(answer.String)
	}
	return
}

const byKey = "SELECT record,input,answer FROM task_runs WHERE scope=? AND key=?"

func (s *Store) TaskRun(ctx context.Context, scope, key string) (TaskRun, error) {
	return scanTask(s.DB().QueryRowContext(ctx, byKey, scope, key))
}

var ErrTaskLimit = errors.New("this task reached its limit for the last 24 hours. Try later")
var ErrParent = errors.New("continue the last finished turn of this task with a new key")

// ReserveTask spends the daily allowance and claims the key and, for a
// continuation, the preceding turn, in the same transaction.
func (s *Store) ReserveTask(ctx context.Context, a TaskRun, after string) (TaskRun, error) {
	err := s.change(ctx, func(tx *sql.Tx) error {
		old, err := scanTask(tx.QueryRow(byKey, a.Scope, a.Key))
		if err == nil {
			a = old
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		var parent any
		if after != "" {
			p, e := scanTask(tx.QueryRow(byKey, a.Scope, after))
			if e != nil || p.Task != a.Task || p.Thread == "" || (p.Status != "question" && p.Status != "done") || p.Kind != a.Kind || p.Model != a.Model || p.Project != a.Project || p.Input.Spec.Shape != a.Input.Spec.Shape || p.Input.Spec.Name == "" {
				return ErrParent
			}
			var used bool
			if e = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM task_runs WHERE parent=?)", p.ID).Scan(&used); e != nil {
				return e
			}
			if used {
				return ErrParent
			}
			parent = p.ID
			a.Parent, a.Thread, a.Link, a.Machine = p.ID, p.Thread, p.Link, p.Machine
		}
		if a.ID == "" {
			now := time.Now().UTC()
			var used int
			if err := tx.QueryRow("SELECT count(*) FROM task_runs WHERE task=? AND started>?", a.Task, now.Add(-24*time.Hour).UnixMilli()).Scan(&used); err != nil {
				return err
			}
			if used >= a.Input.Spec.ADay {
				return ErrTaskLimit
			}
			duration, _ := time.ParseDuration(a.Input.Spec.Timeout)
			a.ID, a.Status, a.Made, a.Deadline = NewID(), "waiting", now, now.Add(duration)
		}
		record, err := json.Marshal(a.TaskAttempt)
		if err != nil {
			return err
		}
		input, err := json.Marshal(a.Input)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO task_runs(id,scope,key,task,started,parent,record,input) VALUES(?,?,?,?,?,?,?,?)", a.ID, a.Scope, a.Key, a.Task, a.Made.UnixMilli(), parent, string(record), string(input))
		return err
	})
	return a, err
}

// Once ended, no late answer, including one from before a hub move, can replace the result.
func (s *Store) UpdateTask(ctx context.Context, a TaskRun) error {
	record, err := json.Marshal(a.TaskAttempt)
	if err != nil {
		return err
	}
	var ended, answer any
	if !a.Ended.IsZero() {
		ended = a.Ended.UnixMilli()
	}
	if a.Answer != nil {
		answer = string(a.Answer)
	}
	return s.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE task_runs SET record=?,ended=?,answer=? WHERE id=? AND ended IS NULL", string(record), ended, answer, a.ID)
		return err
	})
}

func (s *Store) Tasks(ctx context.Context, pending bool) ([]TaskAttempt, error) {
	where := "ORDER BY started DESC,rowid DESC LIMIT 200"
	if pending {
		where = "WHERE ended IS NULL ORDER BY started"
	}
	rows, err := s.DB().QueryContext(ctx, "SELECT record FROM task_runs "+where)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []TaskAttempt
	for rows.Next() {
		var raw string
		var a TaskAttempt
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

func (s *Store) ForgetTasks(ctx context.Context, now time.Time) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE task_runs SET input=NULL,answer=NULL WHERE input IS NOT NULL AND ended<=?", now.Add(-14*24*time.Hour).UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM task_runs WHERE ended<=?", now.Add(-90*24*time.Hour).UnixMilli())
		return err
	})
}
