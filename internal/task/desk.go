// Package task takes one request from a site or a command to a T3 thread.
package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/getlynk/lynk/internal/node"
)

const refusal = "This task can only submit its answer."

// Guard runs before opening a node, even during a daemon update.
func Guard(in io.Reader) int {
	var tool struct {
		Name string `json:"tool_name"`
	}
	b, err := io.ReadAll(io.LimitReader(in, 2<<20+1))
	if err == nil && len(b) <= 2<<20 && json.Unmarshal(b, &tool) == nil && (tool.Name == "ToolSearch" || tool.Name == "mcp__t3-code__t3_submit_output") {
		return 0
	}
	fmt.Fprintln(os.Stderr, refusal)
	return 2
}

var deskLock sync.Mutex

var errHooksOff = errors.New("Claude Code has disableAllHooks on, which switches off the lock of text tasks")

// The desk cannot turn hooks back on when the owner's settings or an administrator's turn all of them off.
func hooksOff() bool {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if home, err := os.UserHomeDir(); dir == "" && err == nil {
		dir = filepath.Join(home, ".claude")
	}
	for _, path := range []string{filepath.Join(dir, "settings.json"), "/etc/claude-code/managed-settings.json", "/Library/Application Support/ClaudeCode/managed-settings.json"} {
		var s struct{ DisableAllHooks bool }
		if b, err := os.ReadFile(path); err == nil && (json.Unmarshal(b, &s) != nil || s.DisableAllHooks) {
			return true
		}
	}
	return false
}

func desk(ctx context.Context, n *node.Node) (string, error) {
	exe := node.Program()
	if !filepath.IsAbs(exe) {
		return "", errors.New("cannot find the installed LYNK")
	}
	if hooksOff() {
		return "", errHooksOff
	}
	dir := n.Data("tasks", "desk")
	if err := lockDesk(ctx, dir, exe); err != nil {
		return "", err
	}
	return dir, nil
}

func lockDesk(ctx context.Context, dir, exe string) error {
	deskLock.Lock()
	defer deskLock.Unlock()
	// If the binary disappears or crashes, the shell itself still refuses the call.
	command := "'" + strings.ReplaceAll(exe, "'", "'\\''") + "' task guard || exit 2"
	type obj = map[string]any
	deny := strings.Fields(`Bash PowerShell Edit Write Read Glob Grep NotebookEdit WebFetch WebSearch Agent Task Skill Workflow
 SendMessage ListAgents RemoteTrigger CronCreate CronDelete CronList ScheduleWakeup Monitor TaskStop PushNotification
 SendToProject SendToProjectContext SavePlugin EnterWorktree ExitWorktree EnterPlanMode ExitPlanMode
 ReadMcpResourceTool ReadMcpResourceDirTool ListMcpResourcesTool AskUserQuestion mcp__lynk`)
	// Keep exact tool names here too. A new tool still needs to pass Guard.
	for _, tool := range strings.Fields(`ci_logs ci_rerun comment_on_issue create_issue create_threads delegate_task
 delete_scheduled_task device_close device_list device_open device_screenshot html_preview html_render
 link_issue link_pull_request link_pull_requests list_issues list_scheduled_tasks list_thread_issues list_thread_pull_requests
 orchestrator_capabilities preview_act preview_dialog preview_evaluate preview_navigate preview_open
 preview_recording_start preview_recording_stop preview_resize preview_set_appearance preview_snapshot
 preview_status preview_wait_for pull_request_create pull_request_list pull_request_merge pull_request_read
 pull_request_respond pull_request_review pull_request_update read_issue read_pull_request_guide request_secret
 run_scheduled_task_now schedule_task send_to_user set_issue_state task_cancel task_status unlink_issue
 unlink_pull_request unlink_pull_requests unwatch_pull_request watch_pull_request write_pull_request_guides t3_attachment_discard
 t3_attachment_prepare_upload t3_background_wait t3_environment_link t3_environment_links t3_environment_preferences_update
 t3_environment_read t3_environment_unlink t3_feedback t3_mcp_server_update t3_mcp_servers_read t3_pending_request
 t3_preview_close t3_preview_list t3_project_clone t3_project_create t3_project_delete t3_project_list t3_project_read
 t3_project_update t3_queue t3_theme_read t3_theme_set t3_thread_configure t3_thread_handoff t3_thread_interrupt
 t3_thread_launch t3_thread_list t3_thread_organize t3_thread_read t3_thread_search t3_thread_send t3_thread_send_attachments
 t3_thread_transfer t3_thread_update t3_thread_wait t3_workflow_stop t3_worktree_handoff t3_worktree_list t3_worktree_status`) {
		deny = append(deny, "mcp__t3-code__"+tool)
	}
	settings := obj{
		// The owner's own instructions and machine notes must not reach an answer that a visitor reads.
		"claudeMdExcludes": []string{"**/CLAUDE.md", "**/CLAUDE.local.md", "**/.claude/rules/**"},
		"permissions":      obj{"deny": deny},
		"env":              obj{"ENABLE_CLAUDEAI_MCP_SERVERS": "false"},
		"hooks":            obj{"PreToolUse": []obj{{"matcher": "*", "hooks": []obj{{"type": "command", "command": command, "timeout": 60}}}}},
	}
	if err := node.WriteJSON(filepath.Join(dir, ".claude", "settings.json"), settings); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	probe.Dir = dir
	probe.Stdin = strings.NewReader(`{"tool_name":"UnknownTool"}`)
	out, err := probe.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || strings.TrimSpace(string(out)) != refusal {
		return errors.New("the task guard did not refuse a tool. Check the LYNK installation")
	}
	return nil
}
