package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

func execRootForTest(cmd *cli.Command, args ...string) (string, error) {
	var out, errOut bytes.Buffer
	cmd.Writer = &out
	cmd.ErrWriter = &errOut
	err := executeStandaloneCmd(cmd, args)
	return out.String(), err
}

func TestCliV3RootHelpVersionAndCompletion(t *testing.T) {
	out, err := execRootForTest(newRootCmd())
	if err != nil {
		t.Fatalf("root with no args: %v", err)
	}
	for _, want := range []string{
		"Status & Inspection",
		"Binding",
		"Configuration",
		"Service Management",
		"Lifecycle",
		"Shortcuts",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("root help missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "start-managed") {
		t.Fatalf("hidden start-managed should not appear in root help:\n%s", out)
	}

	for _, args := range [][]string{{"-v"}, {"--version"}, {"version"}} {
		vOut, vErr := execRootForTest(newRootCmd(), args...)
		if vErr != nil {
			t.Fatalf("%v: %v", args, vErr)
		}
		if !strings.Contains(vOut, "xbctl "+version) {
			t.Fatalf("%v output = %q", args, vOut)
		}
	}

	compOut, compErr := execRootForTest(newRootCmd(), "completion", "bash")
	if compErr != nil {
		t.Fatalf("completion bash: %v", compErr)
	}
	if !strings.Contains(compOut, "complete") {
		t.Fatalf("unexpected bash completion output:\n%s", compOut)
	}

	if _, err := execRootForTest(newRootCmd(), "no-such-command"); err == nil {
		t.Fatal("expected error for unknown command")
	}
}

func TestCliV3HelpDoesNotRequireRoot(t *testing.T) {
	for _, args := range [][]string{
		{"bind", "--help"},
		{"bind", "add-node", "--help"},
		{"bind", "remove-node", "--help"},
		{"upgrade", "--help"},
		{"uninstall", "--help"},
		{"logs", "--help"},
		{"service", "logs", "--help"},
	} {
		out, err := execRootForTest(newRootCmd(), args...)
		if err != nil {
			t.Fatalf("%v returned error: %v", args, err)
		}
		if !strings.Contains(out, "USAGE:") {
			t.Fatalf("%v missing USAGE in help:\n%s", args, out)
		}
	}
}

func TestCliV3ListAndInstanceCommands(t *testing.T) {
	rows := []instanceRow{
		{ID: "inst-1", Mode: "node", Panel: "https://panel.example.com", Target: "node_id=1", Service: "active", Health: "ok"},
		{ID: "inst-2", Mode: "machine", Panel: "https://panel.example.com", Target: "machine_id=9", Service: "active", Health: "disabled"},
	}
	collect := func() ([]instanceRow, error) { return rows, nil }

	textOut, err := execRootForTest(newListCmd(collect))
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(textOut, "inst-1") || !strings.Contains(textOut, "node_id=1") {
		t.Fatalf("unexpected text output:\n%s", textOut)
	}

	jsonOut, err := execRootForTest(newListCmd(collect), "-o", "json")
	if err != nil {
		t.Fatalf("list -o json: %v", err)
	}
	var decoded []instanceRow
	if err := json.Unmarshal([]byte(jsonOut), &decoded); err != nil || len(decoded) != 2 {
		t.Fatalf("list json = %q, err = %v", jsonOut, err)
	}

	if _, err := execRootForTest(newListCmd(collect), "--output", "yaml"); err == nil {
		t.Fatal("expected error for unsupported output format")
	}

	getOut, err := execRootForTest(newInstanceCmd(collect), "get", "inst-2", "--output", "json")
	if err != nil {
		t.Fatalf("instance get: %v", err)
	}
	decoded = nil
	if err := json.Unmarshal([]byte(getOut), &decoded); err != nil || len(decoded) != 1 || decoded[0].ID != "inst-2" {
		t.Fatalf("instance get json = %q, err = %v", getOut, err)
	}

	if _, err := execRootForTest(newInstanceCmd(collect), "get", "missing"); err == nil {
		t.Fatal("expected error for missing instance")
	}
}

func TestCliV3UpgradeShortVersionFlagNotShadowed(t *testing.T) {
	var requestedURL string
	deps := upgradeDeps{
		root: func(string) error { return nil },
		arch: "amd64",
		download: func(url, _ string) error {
			requestedURL = url
			return io.EOF
		},
		binaryPath: filepath.Join(t.TempDir(), "xboard-node"),
		cliPath:    filepath.Join(t.TempDir(), "xbctl"),
	}
	cmd := newRootCmd()
	for i, c := range cmd.Commands {
		if c.Name == "upgrade" {
			cmd.Commands[i] = newUpgradeCmdWith(deps)
			break
		}
	}

	_, err := execRootForTest(cmd, "upgrade", "-v", "v3.0.0")
	if err == nil || !strings.Contains(requestedURL, "/download/v3.0.0/xboard-node-linux-amd64") {
		t.Fatalf("upgrade -v v3.0.0 url = %q, err = %v", requestedURL, err)
	}

	if _, err := execRootForTest(newUpgradeCmdWith(deps), "--unknown"); err == nil {
		t.Fatal("expected error for unknown upgrade flag")
	}
}

func TestCliV3BindCommandsAndShortcuts(t *testing.T) {
	var applied configInitOptions
	var services []string
	var removedTarget struct {
		panel, id         string
		nodeID, machineID int
	}
	deps := bindDeps{
		root: func(string) error { return nil },
		apply: func(opts configInitOptions, _ io.Writer) error {
			applied = opts
			return nil
		},
		service: func(action string, _ ...string) error {
			services = append(services, action)
			return nil
		},
		remove: func(panel string, nodeID, machineID int, id string) error {
			removedTarget.panel = panel
			removedTarget.nodeID = nodeID
			removedTarget.machineID = machineID
			removedTarget.id = id
			return nil
		},
	}

	// bind-node shortcut with legacy --api alias for --panel
	if _, err := execRootForTest(newBindAddNodeCmd("bind-node", "Shortcuts", deps),
		"--api", "https://panel.example.com", "--token", "tok", "--node-id", "42", "--node-type", "vless"); err != nil {
		t.Fatalf("bind-node: %v", err)
	}
	if applied.mode != "node" || applied.panelURL != "https://panel.example.com" || applied.nodeID != 42 || applied.nodeType != "vless" {
		t.Fatalf("unexpected applied opts: %+v", applied)
	}
	if len(services) != 1 || services[0] != "restart" {
		t.Fatalf("services = %v, want [restart]", services)
	}

	// Missing required flag must be caught by urfave/cli
	if _, err := execRootForTest(newBindAddMachineCmd("bind-machine", "Shortcuts", deps), "--panel", "https://panel.example.com"); err == nil {
		t.Fatal("expected missing required flag error on bind-machine")
	}

	// unbind-node shortcut with -n
	if _, err := execRootForTest(newBindRemoveNodeCmd("unbind-node", "Shortcuts", deps), "-a", "https://p.example.com", "-n", "7"); err != nil {
		t.Fatalf("unbind-node: %v", err)
	}
	if removedTarget.panel != "https://p.example.com" || removedTarget.nodeID != 7 {
		t.Fatalf("unexpected removedTarget: %+v", removedTarget)
	}

	// bind remove <instance-id>
	if _, err := execRootForTest(newBindRemoveCmd(deps), "inst-abc"); err != nil {
		t.Fatalf("bind remove: %v", err)
	}
	if removedTarget.id != "inst-abc" {
		t.Fatalf("removedTarget.id = %q, want inst-abc", removedTarget.id)
	}
}
