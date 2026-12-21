package slogx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"connie/internal/infra/privatefs"
)

var logProvider = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

var logHash = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

var logTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$`)

var logValues = map[string][]string{
	"level": strings.Fields("DEBUG INFO WARN ERROR debug info warn error"),
	"event": strings.Fields(`http.listening process.failed http.runtime_error daemon.ready daemon.failed daemon.outbox_failed daemon.router_reply_failed daemon.agent_reply_failed daemon.stopped daemon.presence_stopped cooperative.inbox_unavailable cooperative.delivery_unconfirmed
		im.start_failed im.connected im.reconnecting im.reconnected im.connection_lost
		im.inbox_failed im.message_accepted im.message_submitted im.submit_rejected im.work_retry
		im.reply_failed im.reply_unconfirmed im.reply_posted im.reaction_failed`),
	"operation": strings.Fields("poll recover report release claim consume start attach router worker"),
	"stage":     strings.Fields("execute backoff grant reaction submit read_replies post_replies read_bindings"),
	"result":    strings.Fields("retry failed ok skipped unknown"),
	"reason": strings.Fields(`unavailable denied conflict expired host_timeout ok argument arguments config_read config_invalid
		server_open listen serve shutdown startup_cancelled http_server daemon_replaced credential_expired app_secret_unavailable
		user_credential_unavailable space_unavailable journal_unavailable lock_unavailable logs_unavailable connection_lost request_rejected outcome_unknown rate_limited`),
}

type LogEntry map[string]any

func safeLog(component string, line []byte) LogEntry {
	out := LogEntry{"component": component, "event": "diagnostic"}
	var raw map[string]json.RawMessage
	if json.Unmarshal(line, &raw) != nil {
		return out
	}
	for key, values := range logValues {
		var value string
		if json.Unmarshal(raw[key], &value) == nil && slices.Contains(values, value) {
			out[key] = value
		}
	}
	var stamp string
	if json.Unmarshal(raw["time"], &stamp) == nil && logTime.MatchString(stamp) {
		out["time"] = stamp
	}
	var elapsed int64
	if !bytes.Equal(raw["elapsed_ms"], []byte("null")) && json.Unmarshal(raw["elapsed_ms"], &elapsed) == nil &&
		elapsed >= -(1<<53-1) && elapsed <= 1<<53-1 {
		out["elapsed_ms"] = elapsed
	}
	hashKeys := []string{"task_id_hash", "message_id_hash"}
	if event, _ := out["event"].(string); component == "server" && strings.HasPrefix(event, "im.") {
		hashKeys = append(hashKeys, "connie_message_id_hash", "reply_id_hash", "reply_message_id_hash")
		var provider string
		if json.Unmarshal(raw["provider"], &provider) == nil && provider != "none" && logProvider.MatchString(provider) {
			out["provider"] = provider
		}
		var status int
		if json.Unmarshal(raw["http_status"], &status) == nil && status >= 100 && status <= 599 {
			out["http_status"] = status
		}
	}
	for _, key := range hashKeys {
		var value string
		if json.Unmarshal(raw[key], &value) == nil && logHash.MatchString(value) {
			out[key] = value
		}
	}
	var seq int64
	if json.Unmarshal(raw["event_seq"], &seq) == nil && seq > 0 && seq <= 1<<53-1 {
		out["event_seq"] = seq
	}
	return out
}

func readLog(path string) ([]byte, error) {
	file, err := privatefs.Open(path, os.O_RDONLY, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const limit = 4 * 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if len(data) > limit {
		return nil, errors.New("managed log exceeds size limit")
	}
	return data, err
}

// ReadLogs reads the existing managed log files and applies the public field
// whitelist before returning entries. Follow mode emits one entry at a time.
func ReadLogs(ctx context.Context, home, component string, tail int, follow bool, emit func(entry LogEntry) error) ([]LogEntry, error) {
	names := []string{"server", "daemon"}
	switch component {
	case "all":
	case "server", "daemon":
		names = []string{component}
	default:
		return nil, fmt.Errorf("invalid log component")
	}
	if tail < 0 || tail > 100000 {
		return nil, fmt.Errorf("invalid log tail")
	}
	home, err := filepath.Abs(home)
	if err != nil {
		return nil, err
	}
	logs := filepath.Join(home, "logs")
	previous := make(map[string][]byte)
	read := func(initial bool) ([]LogEntry, error) {
		entries := make([]LogEntry, 0)
		for _, dir := range []string{home, logs} {
			if err := privatefs.CheckDirectory(dir); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return entries, nil
				}
				return nil, err
			}
		}
		for _, name := range names {
			path := filepath.Join(logs, name+".log")
			rotated, err := readLog(path + ".1")
			if err != nil {
				return nil, err
			}
			current, err := readLog(path)
			if err != nil {
				return nil, err
			}
			before := previous[name]
			previous[name] = current
			var fresh []byte
			switch {
			case initial:
				fresh = append(rotated, current...)
			case bytes.HasPrefix(current, before):
				fresh = current[len(before):]
			case bytes.HasPrefix(rotated, before):
				fresh = append(rotated[len(before):], current...)
			default:
				fresh = current
			}
			for _, line := range bytes.Split(fresh, []byte{'\n'}) {
				if len(line) != 0 {
					entries = append(entries, safeLog(name, line))
				}
			}
		}
		sort.SliceStable(entries, func(i, j int) bool {
			left, _ := entries[i]["time"].(string)
			right, _ := entries[j]["time"].(string)
			return left < right
		})
		return entries, nil
	}

	entries, err := read(true)
	if err != nil {
		return nil, err
	}
	entries = entries[max(len(entries)-tail, 0):]
	if !follow {
		return entries, nil
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		for _, entry := range entries {
			if err := emit(entry); err != nil {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-tick.C:
			entries, err = read(false)
			if err != nil {
				return nil, err
			}
		}
	}
}
