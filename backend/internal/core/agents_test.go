package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// agentTestModels is the shared model payload used by the apply tests.
func agentTestModels() []AgentModel {
	return []AgentModel{
		{
			"id":              "test-model",
			"context_window":  128000,
			"max_output":      8192,
			"supports_vision": true,
		},
	}
}

func agentTestWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func agentTestRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // 测试读取自己刚写入的临时文件
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// agentTestSeedConfigs writes a realistic pre-existing config for each client
// and returns path -> original bytes. The files exercise the merge/keep rules:
// unrelated keys, comments, an existing provider section with env_key.
func agentTestSeedConfigs(t *testing.T, home, clientID string) map[string]string {
	t.Helper()
	files := map[string]string{}
	switch clientID {
	case "claude-code":
		files[filepath.Join(home, ".claude", "settings.json")] =
			"{\n  \"theme\": \"dark\",\n  \"env\": {\"KEEP_ME\": \"yes\"},\n  \"permissions\": {\"allow\": [\"Bash\"]}\n}\n"
	case "codex":
		files[filepath.Join(home, ".codex", "config.toml")] =
			"# my codex config\nmodel = \"gpt-5\"\napproval_policy = \"never\"\n\n[model_providers.muxpool2api]\nname = \"old\"\nenv_key = \"OLD_KEY\"\n\n[other]\nflag = true\n"
		files[filepath.Join(home, ".codex", "auth.json")] =
			"{\n  \"OTHER\": \"keep\",\n  \"nested\": {\"a\": 1}\n}\n"
	case "opencode":
		files[filepath.Join(home, ".config", "opencode", "opencode.json")] =
			"{\n  \"theme\": \"tokyonight\",\n  \"custom\": {\"nested\": true},\n  \"provider\": {\n    \"other\": {\"npm\": \"@ai-sdk/openai\"},\n    \"muxpool2api\": {\"options\": {\"timeout\": 123}, \"models\": {\"stale-model\": {\"limit\": {\"context\": 1}}}}\n  }\n}\n"
	case "dsh":
		files[filepath.Join(home, ".dsh", "settings.yaml")] =
			"# dsh user settings\ntheme: dark\nllm-pi-ai:\n  providers:\n    other:\n      baseURL: \"http://example.invalid\"\n# keep tail comment\n"
		files[filepath.Join(home, ".dsh", ".credentials.yaml")] =
			"# creds comment\nOTHER: \"keep\"\n"
	case "crush":
		files[filepath.Join(home, ".config", "crush", "crush.json")] =
			"{\n  \"theme\": \"charm\",\n  \"providers\": {\"mine\": {\"type\": \"openai\"}}\n}\n"
	case "zcode":
		files[filepath.Join(home, ".zcode", "v2", "provider_config.json")] =
			"{\n  \"schemaVersion\": 1,\n  \"config\": {\n    \"providerOrder\": [],\n    \"providerConfigRules\": {\"providerRules\": []}\n  },\n  \"other\": {\"keep\": true}\n}\n"
	default:
		t.Fatalf("unknown client fixture %q", clientID)
	}
	for path, content := range files {
		agentTestWrite(t, path, content)
	}
	return files
}

// TestAgentIntegrateRestoreAllClients pins the full write+restore round trip
// for all six clients: 0600 on every written file, the provider/key present,
// then byte-exact restoration of every pre-existing file.
func TestAgentIntegrateRestoreAllClients(t *testing.T) {
	clients := []string{"claude-code", "codex", "opencode", "dsh", "crush", "zcode"}
	models := agentTestModels()
	for _, clientID := range clients {
		t.Run(clientID, func(t *testing.T) {
			home := t.TempDir()
			accounts := t.TempDir()
			originals := agentTestSeedConfigs(t, home, clientID)

			result, err := AgentIntegrate(accounts, clientID, "http://127.0.0.1:9999", "sk-agent-test", "test-model", models, home)
			if err != nil {
				t.Fatalf("integrate %s: %v", clientID, err)
			}
			if len(result.Files) == 0 {
				t.Fatalf("integrate %s: no files recorded", clientID)
			}
			if result.Client != clientID {
				t.Errorf("result client = %q, want %q", result.Client, clientID)
			}
			if result.AppliedAt == "" {
				t.Errorf("result applied_at is empty")
			}
			for _, f := range result.Files {
				info, statErr := os.Stat(f.Path)
				if statErr != nil {
					t.Fatalf("stat %s: %v", f.Path, statErr)
				}
				if got := info.Mode().Perm(); got != 0o600 {
					t.Errorf("%s mode = %04o, want 0600", f.Path, got)
				}
				if f.Bytes == 0 || f.SHA256 == "" {
					t.Errorf("%s missing state bytes/sha", f.Path)
				}
				data, readErr := os.ReadFile(f.Path)
				if readErr != nil {
					t.Fatalf("read %s: %v", f.Path, readErr)
				}
				if _, existed := originals[f.Path]; existed && bytes.Equal(data, []byte(originals[f.Path])) {
					t.Errorf("%s was not updated by integrate", f.Path)
				}
			}

			written, err := os.ReadFile(filepath.Join(accounts, AgentStateFilename)) //nolint:gosec // 测试读取临时目录
			if err != nil {
				t.Fatalf("read state: %v", err)
			}
			var state map[string]json.RawMessage
			if err := json.Unmarshal(written, &state); err != nil {
				t.Fatalf("state is not a JSON object: %v", err)
			}
			if _, ok := state[clientID]; !ok {
				t.Errorf("state has no %q record", clientID)
			}

			restored, err := AgentRestore(accounts, clientID, home)
			if err != nil {
				t.Fatalf("restore %s: %v", clientID, err)
			}
			if len(restored.Restored) != len(result.Files) {
				t.Errorf("restored %d files, recorded %d", len(restored.Restored), len(result.Files))
			}
			for _, f := range result.Files {
				if original, existed := originals[f.Path]; existed {
					if got := agentTestRead(t, f.Path); got != original {
						t.Errorf("%s was not restored byte-for-byte\n got: %q\nwant: %q", f.Path, got, original)
					}
				} else if _, err := os.Stat(f.Path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s should have been deleted, stat err = %v", f.Path, err)
				}
			}
		})
	}
}

// TestAgentRestoreDeletesOwnFilesAndEmptyParents covers a fresh install: the
// files are self-created and restore removes them plus the empty directories.
func TestAgentRestoreDeletesOwnFilesAndEmptyParents(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	result, err := AgentIntegrate(accounts, "claude-code", "http://127.0.0.1:9999", "sk-key", "", nil, home)
	if err != nil {
		t.Fatalf("integrate: %v", err)
	}
	path := filepath.Join(home, ".claude", "settings.json")
	if len(result.Files) != 1 || result.Files[0].Path != path {
		t.Fatalf("unexpected files: %+v", result.Files)
	}
	if result.Files[0].Existed {
		t.Errorf("fresh file should be recorded as not existed")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected settings at %s: %v", path, err)
	}
	if _, err := AgentRestore(accounts, "claude-code", home); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("self-created file should be deleted, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("empty parent dir should be pruned, stat err = %v", err)
	}
	if _, err := os.Stat(home); err != nil {
		t.Errorf("injected home itself must not be removed: %v", err)
	}
}

// TestAgentDeepMergePreservesUserJSON checks that only the muxpool2api subtree is
// touched and opencode's models snapshot is replaced wholesale.
func TestAgentDeepMergePreservesUserJSON(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	path := filepath.Join(home, ".config", "opencode", "opencode.json")
	original := agentTestRead(t, func() string {
		agentTestSeedConfigs(t, home, "opencode")
		return path
	}())
	models := []AgentModel{{"id": "new-model", "context_window": 1000, "max_output": 200}}
	if _, err := AgentIntegrate(accounts, "opencode", "http://127.0.0.1:9999/v1", "sk-merge", "new-model", models, home); err != nil {
		t.Fatalf("integrate: %v", err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(agentTestRead(t, path)), &data); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if data["theme"] != "tokyonight" {
		t.Errorf("top-level user key lost: %v", data["theme"])
	}
	custom, _ := data["custom"].(map[string]any)
	if custom["nested"] != true {
		t.Errorf("nested user key lost: %v", data["custom"])
	}
	provider, _ := data["provider"].(map[string]any)
	if other, _ := provider["other"].(map[string]any); other["npm"] != "@ai-sdk/openai" {
		t.Errorf("unrelated provider lost: %v", provider["other"])
	}
	wb, _ := provider["muxpool2api"].(map[string]any)
	options, _ := wb["options"].(map[string]any)
	if options["timeout"] != float64(123) {
		t.Errorf("existing muxpool2api.options key lost in deep merge: %v", wb["options"])
	}
	if options["baseURL"] != "http://127.0.0.1:9999/v1" || options["apiKey"] != "sk-merge" {
		t.Errorf("provider options not written: %v", options)
	}
	gotModels, _ := wb["models"].(map[string]any)
	if len(gotModels) != 1 {
		t.Errorf("opencode models snapshot not replaced: %v", gotModels)
	}
	if _, stale := gotModels["stale-model"]; stale {
		t.Errorf("stale model survived snapshot replacement: %v", gotModels)
	}
	if _, fresh := gotModels["new-model"]; !fresh {
		t.Errorf("new model missing from snapshot: %v", gotModels)
	}
	if data["model"] != "muxpool2api/new-model" {
		t.Errorf("model selection not recorded: %v", data["model"])
	}

	if _, err := AgentRestore(accounts, "opencode", home); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := agentTestRead(t, path); got != original {
		t.Errorf("opencode restore is not byte-exact")
	}
}

// TestAgentDSHYAMLCommentsPreserved drives the YAML text upserter through the
// dsh legacy settings + credentials and checks comments and unrelated lines.
func TestAgentDSHYAMLCommentsPreserved(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	originals := agentTestSeedConfigs(t, home, "dsh")
	settings := filepath.Join(home, ".dsh", "settings.yaml")
	credentials := filepath.Join(home, ".dsh", ".credentials.yaml")

	if _, err := AgentIntegrate(accounts, "dsh", "http://127.0.0.1:9999", "sk-dsh", "test-model", agentTestModels(), home); err != nil {
		t.Fatalf("integrate: %v", err)
	}
	gotSettings := agentTestRead(t, settings)
	for _, want := range []string{
		"# dsh user settings",
		"theme: dark",
		"baseURL: \"http://example.invalid\"",
		"# keep tail comment",
		"muxpool2api",
	} {
		if !strings.Contains(gotSettings, want) {
			t.Errorf("settings.yaml lost %q:\n%s", want, gotSettings)
		}
	}
	if strings.Contains(gotSettings, "\t") {
		t.Errorf("settings.yaml should not be indented with tabs")
	}
	gotCreds := agentTestRead(t, credentials)
	for _, want := range []string{"# creds comment", "OTHER: \"keep\"", AgentCredentialRef, "sk-dsh"} {
		if !strings.Contains(gotCreds, want) {
			t.Errorf(".credentials.yaml lost %q:\n%s", want, gotCreds)
		}
	}

	if _, err := AgentRestore(accounts, "dsh", home); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if agentTestRead(t, settings) != originals[settings] || agentTestRead(t, credentials) != originals[credentials] {
		t.Errorf("dsh restore is not byte-exact")
	}
}

// TestAgentDSHProfilePatch verifies profiles/*/cordis.patch.yml is preferred
// and that an existing legacy settings.yaml is still kept in sync.
func TestAgentDSHProfilePatch(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	patch := filepath.Join(home, ".dsh", "profiles", "default", "cordis.patch.yml")
	settings := filepath.Join(home, ".dsh", "settings.yaml")
	cred := filepath.Join(home, ".dsh", ".credentials.yaml")
	agentTestWrite(t, patch, "# profile patch comment\nproviders:\n  other:\n    enabled: false\n")
	agentTestWrite(t, settings, "# legacy settings\ntheme: dark\n")
	agentTestWrite(t, cred, "# creds\n")

	result, err := AgentIntegrate(accounts, "dsh", "http://127.0.0.1:9999", "sk-patch", "test-model", agentTestModels(), home)
	if err != nil {
		t.Fatalf("integrate: %v", err)
	}
	paths := map[string]bool{}
	for _, f := range result.Files {
		paths[f.Path] = true
	}
	if !paths[patch] || !paths[settings] || !paths[cred] {
		t.Errorf("expected patch+settings+credentials, got %v", paths)
	}
	gotPatch := agentTestRead(t, patch)
	if !strings.Contains(gotPatch, "# profile patch comment") || !strings.Contains(gotPatch, "muxpool2api") {
		t.Errorf("patch content unexpected:\n%s", gotPatch)
	}
	if !strings.Contains(agentTestRead(t, settings), "muxpool2api") {
		t.Errorf("existing legacy settings.yaml should be kept in sync")
	}
	origPatch := agentTestRead(t, patch)
	if _, err := AgentRestore(accounts, "dsh", home); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if agentTestRead(t, patch) == origPatch {
		t.Errorf("patch should be restored to its original content")
	}
}

// TestAgentCodexTOMLCommentPreservation checks the TOML text upserter keeps
// comments and unrelated keys while replacing the old env_key credential.
func TestAgentCodexTOMLCommentPreservation(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	originals := agentTestSeedConfigs(t, home, "codex")
	configPath := filepath.Join(home, ".codex", "config.toml")
	authPath := filepath.Join(home, ".codex", "auth.json")

	// model is intentionally empty: unrelated existing model must survive.
	if _, err := AgentIntegrate(accounts, "codex", "http://127.0.0.1:9999", "sk-codex", "", agentTestModels(), home); err != nil {
		t.Fatalf("integrate: %v", err)
	}
	got := agentTestRead(t, configPath)
	for _, want := range []string{
		"# my codex config",
		"model = \"gpt-5\"",
		"approval_policy = \"never\"",
		"[other]",
		"flag = true",
		"experimental_bearer_token = \"sk-codex\"",
		"model_provider = \"muxpool2api\"",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("config.toml lost %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "env_key") {
		t.Errorf("old env_key should have been removed:\n%s", got)
	}
	if strings.Count(got, "experimental_bearer_token") != 1 {
		t.Errorf("expected exactly one experimental_bearer_token line:\n%s", got)
	}
	var auth map[string]any
	if err := json.Unmarshal([]byte(agentTestRead(t, authPath)), &auth); err != nil {
		t.Fatalf("auth.json invalid: %v", err)
	}
	if auth["OPENAI_API_KEY"] != "sk-codex" || auth["OTHER"] != "keep" {
		t.Errorf("auth.json merge unexpected: %v", auth)
	}

	if _, err := AgentRestore(accounts, "codex", home); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if agentTestRead(t, configPath) != originals[configPath] || agentTestRead(t, authPath) != originals[authPath] {
		t.Errorf("codex restore is not byte-exact")
	}
}

// TestAgentRefusesOversizeFile checks the 8 MB limit: no write, readable error.
func TestAgentRefusesOversizeFile(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	big := append([]byte("{\"padding\": \""), bytes.Repeat([]byte("x"), AgentMaxConfigBytes)...)
	big = append(big, []byte("\"}")...)
	if len(big) <= AgentMaxConfigBytes {
		t.Fatalf("test setup: file size %d not over limit", len(big))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, big, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := AgentIntegrate(accounts, "claude-code", "http://127.0.0.1:9999", "sk", "", nil, home)
	if err == nil {
		t.Fatalf("expected an error for a >8MB config")
	}
	if !IsAgentConfigError(err) || !strings.Contains(err.Error(), "refusing to edit") {
		t.Errorf("unexpected error: %v", err)
	}
	after, readErr := os.ReadFile(path) //nolint:gosec // 测试读取自己写入的临时文件
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(after, big) {
		t.Errorf("oversize file was modified")
	}
}

// TestAgentBackupRotationKeepsTen runs twelve integrate+restore cycles (all
// within the same second) and expects exactly ten backups left for settings.json.
func TestAgentBackupRotationKeepsTen(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	originals := agentTestSeedConfigs(t, home, "claude-code")
	settingsPath := filepath.Join(home, ".claude", "settings.json")

	for i := 0; i < 12; i++ {
		if _, err := AgentIntegrate(accounts, "claude-code", "http://127.0.0.1:9999", fmt.Sprintf("sk-%d", i), "", nil, home); err != nil {
			t.Fatalf("integrate %d: %v", i, err)
		}
		if _, err := AgentRestore(accounts, "claude-code", home); err != nil {
			t.Fatalf("restore %d: %v", i, err)
		}
		if got := agentTestRead(t, settingsPath); got != originals[settingsPath] {
			t.Fatalf("cycle %d did not restore the original bytes", i)
		}
	}
	dir := filepath.Join(accounts, AgentBackupDirname, "claude-code")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read backups: %v", err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if len(names) != AgentBackupKeep {
		t.Fatalf("backup count = %d, want %d: %v", len(names), AgentBackupKeep, names)
	}
	for _, name := range names {
		if _, _, base, ok := agentBackupName(name); !ok || base != "settings.json" {
			t.Errorf("unexpected backup file name %q", name)
		}
		info, statErr := os.Stat(filepath.Join(dir, name))
		if statErr != nil {
			t.Fatal(statErr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("backup %s mode = %04o, want 0600", name, info.Mode().Perm())
		}
	}
	if _, err := AgentRestore(accounts, "claude-code", home); err == nil {
		t.Errorf("restore after the final cycle should fail: no state record remains")
	}
}

// TestAgentReintegrateKeepsEarliestBackup checks the Python rule: a second
// integrate without a restore keeps pointing at the very first backup.
func TestAgentReintegrateKeepsEarliestBackup(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	originals := agentTestSeedConfigs(t, home, "claude-code")
	settingsPath := filepath.Join(home, ".claude", "settings.json")

	first, err := AgentIntegrate(accounts, "claude-code", "http://127.0.0.1:9999", "sk-first", "", nil, home)
	if err != nil {
		t.Fatalf("first integrate: %v", err)
	}
	if len(first.Files) != 1 || first.Files[0].Backup == nil {
		t.Fatalf("first integrate did not record a backup: %+v", first.Files)
	}
	backupPath := *first.Files[0].Backup
	if filepath.IsAbs(backupPath) {
		t.Errorf("new backup ref must be relative, got %q", backupPath)
	}
	if got := agentTestRead(t, filepath.Join(accounts, filepath.FromSlash(backupPath))); got != originals[settingsPath] {
		t.Errorf("first backup does not hold the original bytes")
	}

	second, err := AgentIntegrate(accounts, "claude-code", "http://127.0.0.1:9999", "sk-second", "", nil, home)
	if err != nil {
		t.Fatalf("second integrate: %v", err)
	}
	if second.Files[0].Backup == nil || *second.Files[0].Backup != backupPath {
		t.Errorf("second integrate changed the backup pointer: %v -> %v", backupPath, second.Files[0].Backup)
	}
	entries, err := os.ReadDir(filepath.Join(accounts, AgentBackupDirname, "claude-code"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("re-integrate should not add another backup, got %d entries", len(entries))
	}
	if _, err := AgentRestore(accounts, "claude-code", home); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := agentTestRead(t, settingsPath); got != originals[settingsPath] {
		t.Errorf("restore after re-integrate did not return to the original bytes")
	}
}

// TestAgentStatePreservesUnknownFields stores an unrelated top-level key in
// integration-state.json and confirms it survives integrate/restore.
func TestAgentStatePreservesUnknownFields(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	statePath := filepath.Join(accounts, AgentStateFilename)
	agentTestWrite(t, statePath, `{"unknown_top":{"keep":"me"},"version":7}`)
	agentTestSeedConfigs(t, home, "crush")

	if _, err := AgentIntegrate(accounts, "crush", "http://127.0.0.1:9999", "sk-crush", "", agentTestModels(), home); err != nil {
		t.Fatalf("integrate: %v", err)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal([]byte(agentTestRead(t, statePath)), &state); err != nil {
		t.Fatalf("state invalid: %v", err)
	}
	var top map[string]any
	if err := json.Unmarshal([]byte(agentTestRead(t, statePath)), &top); err != nil {
		t.Fatalf("state invalid: %v", err)
	}
	if !reflect.DeepEqual(top["unknown_top"], map[string]any{"keep": "me"}) || top["version"] != float64(7) {
		t.Errorf("unknown state fields lost: %s", agentTestRead(t, statePath))
	}
	if _, ok := state["crush"]; !ok {
		t.Errorf("crush state record missing")
	}
	if _, err := AgentRestore(accounts, "crush", home); err != nil {
		t.Fatalf("restore: %v", err)
	}
	var after map[string]json.RawMessage
	if err := json.Unmarshal([]byte(agentTestRead(t, statePath)), &after); err != nil {
		t.Fatalf("state invalid after restore: %v", err)
	}
	if err := json.Unmarshal([]byte(agentTestRead(t, statePath)), &top); err != nil {
		t.Fatalf("state invalid after restore: %v", err)
	}
	if !reflect.DeepEqual(top["unknown_top"], map[string]any{"keep": "me"}) || top["version"] != float64(7) {
		t.Errorf("unknown state fields lost after restore: %s", agentTestRead(t, statePath))
	}
	if _, ok := after["crush"]; ok {
		t.Errorf("crush state record should be removed after restore")
	}
}

// TestAgentModelSelectionRoundTrip pins settings.json persistence: unknown
// keys survive, ordering is preserved and values are cleaned.
func TestAgentModelSelectionRoundTrip(t *testing.T) {
	accounts := t.TempDir()
	if selection, configured := AgentModelSelection(accounts); configured || len(selection) != 0 {
		t.Errorf("fresh selection = %v, %v; want empty, false", selection, configured)
	}
	settingsPath := filepath.Join(accounts, "settings.json")
	agentTestWrite(t, settingsPath, `{"api_key":"sk-keep","custom":{"x":1}}`)
	selection, err := SetAgentModelSelection(accounts, []any{"a", " b ", "a", "", 42, "c"})
	if err != nil {
		t.Fatalf("set selection: %v", err)
	}
	if strings.Join(selection, ",") != "a,b,c" {
		t.Errorf("cleaned selection = %v", selection)
	}
	got, configured := AgentModelSelection(accounts)
	if !configured || strings.Join(got, ",") != "a,b,c" {
		t.Errorf("round trip = %v, %v", got, configured)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(agentTestRead(t, settingsPath)), &raw); err != nil {
		t.Fatalf("settings invalid: %v", err)
	}
	if string(raw["api_key"]) != `"sk-keep"` {
		t.Errorf("unknown settings fields lost: %s", agentTestRead(t, settingsPath))
	}
	var settingsTop map[string]any
	if err := json.Unmarshal([]byte(agentTestRead(t, settingsPath)), &settingsTop); err != nil {
		t.Fatalf("settings invalid: %v", err)
	}
	if !reflect.DeepEqual(settingsTop["custom"], map[string]any{"x": float64(1)}) {
		t.Errorf("unknown settings fields lost: %s", agentTestRead(t, settingsPath))
	}
	if _, err := SetAgentModelSelection(accounts, []any{}); err != nil {
		t.Fatalf("set empty selection: %v", err)
	}
	if got, configured := AgentModelSelection(accounts); !configured || len(got) != 0 {
		t.Errorf("empty selection should be configured, got %v, %v", got, configured)
	}
}

// TestAgentOverviewListsAllClients ensures all six clients appear and that
// overview reflects the applied state.
func TestAgentOverviewListsAllClients(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	ids := AgentClientIDs()
	if len(ids) != 6 {
		t.Fatalf("AgentClientIDs = %v, want 6", ids)
	}
	overview := AgentOverview(accounts, home)
	for _, id := range ids {
		if _, ok := overview[id]; !ok {
			t.Errorf("overview missing %q", id)
		}
	}
	if overview["claude-code"].Configured {
		t.Errorf("claude-code should not be configured yet")
	}
	if _, err := AgentIntegrate(accounts, "claude-code", "http://127.0.0.1:9999", "sk-over", "", nil, home); err != nil {
		t.Fatalf("integrate: %v", err)
	}
	overview = AgentOverview(accounts, home)
	entry := overview["claude-code"]
	if !entry.Configured || entry.Applied == nil || entry.Applied.Files != 1 {
		t.Errorf("applied overview unexpected: %+v", entry)
	}
}

// TestAgentUnknownClientIsConfigError checks a readable 400-class error.
func TestAgentUnknownClientIsConfigError(t *testing.T) {
	_, err := AgentIntegrate(t.TempDir(), "nope", "http://127.0.0.1:1", "k", "", nil, t.TempDir())
	if err == nil || !IsAgentConfigError(err) || !strings.Contains(err.Error(), "unknown client") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestAgentBackupStateIsPortable pins that the state ledger never stores the
// accounts directory: after moving accounts (new checkout / new machine) the
// restore still lands on the original bytes.
func TestAgentBackupStateIsPortable(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	originals := agentTestSeedConfigs(t, home, "claude-code")
	settingsPath := filepath.Join(home, ".claude", "settings.json")

	if _, err := AgentIntegrate(accounts, "claude-code", "http://127.0.0.1:9999", "sk-key", "", nil, home); err != nil {
		t.Fatalf("integrate: %v", err)
	}
	stateRaw := agentTestRead(t, filepath.Join(accounts, AgentStateFilename))
	if strings.Contains(stateRaw, accounts) {
		t.Errorf("state ledger leaks the accounts directory: %s", stateRaw)
	}

	moved := filepath.Join(t.TempDir(), "moved-accounts")
	if err := os.Rename(accounts, moved); err != nil {
		t.Fatalf("move accounts: %v", err)
	}
	if _, err := AgentRestore(moved, "claude-code", home); err != nil {
		t.Fatalf("restore after move: %v", err)
	}
	if got := agentTestRead(t, settingsPath); got != originals[settingsPath] {
		t.Errorf("restore after move did not restore original bytes")
	}
}

// TestAgentRestoreLegacyAbsoluteBackup keeps backward compatibility with state
// ledgers written before backup refs became relative.
func TestAgentRestoreLegacyAbsoluteBackup(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	originals := agentTestSeedConfigs(t, home, "claude-code")
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	original := originals[settingsPath]

	legacyDir := t.TempDir()
	legacyBackup := filepath.Join(legacyDir, "20260101-000000-settings.json")
	agentTestWrite(t, legacyBackup, original)
	agentTestWrite(t, settingsPath, "{\"already\":\"integrated\"}\n")
	agentTestWrite(t, filepath.Join(accounts, AgentStateFilename), fmt.Sprintf(
		`{"claude-code":{"applied_at":"2026-01-01 00:00:00","base_url":"http://127.0.0.1:9999","model":null,"files":[{"path":%q,"existed":true,"backup":%q,"sha256":%q,"bytes":1}]}}`,
		settingsPath, legacyBackup, agentSHA256([]byte("{\"already\":\"integrated\"}\n"))))

	if _, err := AgentRestore(accounts, "claude-code", home); err != nil {
		t.Fatalf("restore legacy: %v", err)
	}
	if got := agentTestRead(t, settingsPath); got != original {
		t.Errorf("legacy absolute backup was not restored")
	}
}

// TestAgentRestoreLegacyBackupFoundInAccounts covers a ledger that still has an
// absolute path while the backup itself now lives in the current accounts dir.
func TestAgentRestoreLegacyBackupFoundInAccounts(t *testing.T) {
	home := t.TempDir()
	accounts := t.TempDir()
	originals := agentTestSeedConfigs(t, home, "claude-code")
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	original := originals[settingsPath]

	agentTestWrite(t, filepath.Join(accounts, AgentBackupDirname, "claude-code", "20260101-000000-settings.json"), original)
	agentTestWrite(t, settingsPath, "{}\n")
	agentTestWrite(t, filepath.Join(accounts, AgentStateFilename), fmt.Sprintf(
		`{"claude-code":{"applied_at":"2026-01-01 00:00:00","base_url":"http://127.0.0.1:9999","model":null,"files":[{"path":%q,"existed":true,"backup":%q,"sha256":%q,"bytes":1}]}}`,
		settingsPath, "/nonexistent/old-root/accounts/agent-backups/claude-code/20260101-000000-settings.json", agentSHA256([]byte("{}\n"))))

	if _, err := AgentRestore(accounts, "claude-code", home); err != nil {
		t.Fatalf("restore legacy fallback: %v", err)
	}
	if got := agentTestRead(t, settingsPath); got != original {
		t.Errorf("fallback to accounts-dir backup failed")
	}
}
