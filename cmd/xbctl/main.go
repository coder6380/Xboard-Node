package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v3"
	"xboard-node/internal/config"
)

const (
	defaultConfigPath      = "/etc/xboard-node/config.yml"
	defaultMetaPath        = "/etc/xboard-node/install-meta.json"
	defaultCredentialsPath = "/etc/xboard-node/credentials.env"
	defaultBinaryPath      = "/usr/local/bin/xboard-node"
	defaultCLIPath         = "/usr/local/bin/xbctl"
	serviceName            = "xboard-node.service"
	serviceFilePath        = "/etc/systemd/system/xboard-node.service"
	defaultInstallRoot     = "/etc/xboard-node"
	downloadBase           = "https://github.com/coder6380/Xboard-Node/releases"
)

var (
	version   = "dev"
	buildTime = "unknown"
)

type instanceRow struct {
	ID      string `json:"id"`
	Mode    string `json:"mode"`
	Panel   string `json:"panel"`
	Target  string `json:"target"`
	Service string `json:"service"`
	Health  string `json:"health"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	return executeStandaloneCmd(newRootCmd(), args)
}

func executeStandaloneCmd(cmd *cli.Command, args []string) error {
	configureSilentErrors(cmd)
	fullArgs := make([]string, 0, len(args)+1)
	fullArgs = append(fullArgs, cmd.Name)
	fullArgs = append(fullArgs, args...)
	return cmd.Run(context.Background(), fullArgs)
}

func configureSilentErrors(cmd *cli.Command) {
	if cmd.OnUsageError == nil {
		cmd.OnUsageError = func(_ context.Context, _ *cli.Command, err error, _ bool) error {
			return err
		}
	}
	if cmd.ExitErrHandler == nil {
		cmd.ExitErrHandler = func(context.Context, *cli.Command, error) {}
	}
	for _, sub := range cmd.Commands {
		configureSilentErrors(sub)
	}
}

func cmdWriter(cmd *cli.Command) io.Writer {
	if cmd != nil && cmd.Writer != nil {
		return cmd.Writer
	}
	return os.Stdout
}

func noArgsValidator(_ context.Context, cmd *cli.Command) error {
	if cmd.Args().Present() {
		return fmt.Errorf("unexpected argument(s): %s", strings.Join(cmd.Args().Slice(), " "))
	}
	return nil
}

func parentSubcommandAction(_ context.Context, cmd *cli.Command) error {
	if cmd.Args().Present() {
		return fmt.Errorf("unknown %s command: %s", cmd.Name, cmd.Args().First())
	}
	return cli.ShowSubcommandHelp(cmd)
}

func newRootCmd() *cli.Command {
	var showVersion bool
	cmds := []*cli.Command{
		newStartManagedCmd(),
		newStatusCmd(),
		newListCmd(collectInstanceRows),
		newInstanceCmd(collectInstanceRows),
		newHealthCmd(),
		newServiceCmd(),
		newBindCmd(),
		newConfigCmd(),
		newUpgradeCmd(),
		newUninstallCmd(),
		newVersionCmd(),
	}
	cmds = append(cmds, newServiceShortcutCmds()...)
	cmds = append(cmds, newBindShortcutCmds()...)

	return &cli.Command{
		Name:                  "xbctl",
		Usage:                 "Control CLI for xboard-node",
		HideVersion:           true,
		EnableShellCompletion: true,
		Suggest:               true,
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:        "version",
				Aliases:     []string{"v"},
				Usage:       "Print xbctl version information",
				Local:       true,
				HideDefault: true,
				Destination: &showVersion,
			},
		},
		Commands: cmds,
		Action: func(_ context.Context, cmd *cli.Command) error {
			if showVersion {
				_, err := fmt.Fprintf(cmdWriter(cmd), "xbctl %s (built %s)\n", version, buildTime)
				return err
			}
			if cmd.Args().Present() {
				return fmt.Errorf("unknown command: %s", cmd.Args().First())
			}
			return cli.ShowRootCommandHelp(cmd)
		},
	}
}

func newStartManagedCmd() *cli.Command {
	return &cli.Command{
		Name:         "start-managed",
		Usage:        "Internal systemd/OpenRC launcher",
		Hidden:       true,
		ArgValidator: noArgsValidator,
		Action: func(context.Context, *cli.Command) error {
			return startManagedProcess()
		},
	}
}

func newStatusCmd() *cli.Command {
	return &cli.Command{
		Name:         "status",
		Usage:        "Show xboard-node service, health, and instance overview",
		Category:     "Status & Inspection",
		ArgValidator: noArgsValidator,
		Action: func(_ context.Context, cmd *cli.Command) error {
			return runStatusWithWriter(cmdWriter(cmd), defaultMetaPath, systemctlState, instanceAwareHealth, collectInstanceRows)
		},
	}
}

func newListCmd(collect func() ([]instanceRow, error)) *cli.Command {
	output := "text"
	return &cli.Command{
		Name:         "list",
		Usage:        "List configured instances",
		Category:     "Status & Inspection",
		ArgValidator: noArgsValidator,
		Flags:        []cli.Flag{outputFlag(&output)},
		Action: func(_ context.Context, cmd *cli.Command) error {
			return printCollectedRows(cmdWriter(cmd), output, collect)
		},
	}
}

func newInstanceCmd(collect func() ([]instanceRow, error)) *cli.Command {
	var listOutput, getOutput string
	return &cli.Command{
		Name:     "instance",
		Usage:    "Inspect configured instances",
		Category: "Status & Inspection",
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.Args().Present() {
				return fmt.Errorf("unknown instance command: %s", cmd.Args().First())
			}
			return printCollectedRows(cmdWriter(cmd), "text", collect)
		},
		Commands: []*cli.Command{
			{
				Name:         "list",
				Usage:        "List configured instances",
				ArgValidator: noArgsValidator,
				Flags:        []cli.Flag{outputFlag(&listOutput)},
				Action: func(_ context.Context, cmd *cli.Command) error {
					return printCollectedRows(cmdWriter(cmd), listOutput, collect)
				},
			},
			{
				Name:      "get",
				Usage:     "Show a single instance by ID",
				ArgsUsage: "<id>",
				Flags:     []cli.Flag{outputFlag(&getOutput)},
				Action: func(_ context.Context, cmd *cli.Command) error {
					if cmd.Args().Len() != 1 {
						return errors.New("usage: xbctl instance get <id> [--output text|json]")
					}
					if err := validateOutputFormat(getOutput); err != nil {
						return err
					}
					rows, err := collect()
					if err != nil {
						return err
					}
					targetID := cmd.Args().First()
					for _, row := range rows {
						if row.ID == targetID {
							return printRowsTo(cmdWriter(cmd), []instanceRow{row}, getOutput)
						}
					}
					return fmt.Errorf("instance not found: %s", targetID)
				},
			},
		},
	}
}

func newHealthCmd() *cli.Command {
	return &cli.Command{
		Name:         "health",
		Usage:        "Probe the local health check endpoint",
		Category:     "Status & Inspection",
		ArgValidator: noArgsValidator,
		Action: func(_ context.Context, cmd *cli.Command) error {
			return runHealthWithWriter(cmdWriter(cmd), instanceAwareHealth)
		},
	}
}

func newVersionCmd() *cli.Command {
	return &cli.Command{
		Name:         "version",
		Usage:        "Print xbctl version information",
		ArgValidator: noArgsValidator,
		Action: func(_ context.Context, cmd *cli.Command) error {
			_, err := fmt.Fprintf(cmdWriter(cmd), "xbctl %s (built %s)\n", version, buildTime)
			return err
		},
	}
}

func outputFlag(dest *string) cli.Flag {
	return &cli.StringFlag{
		Name:        "output",
		Aliases:     []string{"o"},
		Value:       "text",
		Usage:       "Output format (text|json)",
		Destination: dest,
	}
}

func validateOutputFormat(output string) error {
	if output != "text" && output != "json" {
		return fmt.Errorf("unsupported --output format: %s (must be text or json)", output)
	}
	return nil
}

func printCollectedRows(out io.Writer, output string, collect func() ([]instanceRow, error)) error {
	if err := validateOutputFormat(output); err != nil {
		return err
	}
	rows, err := collect()
	if err != nil {
		return err
	}
	return printRowsTo(out, rows, output)
}

// runStatusWith 注入文件路径和探测函数，避免测试访问实际系统。
func runStatusWith(metaPath string, service, healthProbe func() string, collect func() ([]instanceRow, error)) error {
	return runStatusWithWriter(os.Stdout, metaPath, service, healthProbe, collect)
}

func runStatusWithWriter(out io.Writer, metaPath string, service, healthProbe func() string, collect func() ([]instanceRow, error)) error {
	_, _ = fmt.Fprintln(out, "xboard-node status")
	_, _ = fmt.Fprintln(out)

	ver := "unknown"
	if meta, err := loadInstallMeta(metaPath); err == nil {
		ver = meta.Version
	}
	_, _ = fmt.Fprintf(out, "  version:  %s\n", ver)
	_, _ = fmt.Fprintf(out, "  service:  %s\n", service())
	_, _ = fmt.Fprintf(out, "  health:   %s\n", healthProbe())
	_, _ = fmt.Fprintln(out)

	rows, err := collect()
	if err != nil {
		_, _ = fmt.Fprintf(out, "  (no instances found: %v)\n", err)
		return nil
	}
	return printRowsTo(out, rows, "text")
}

// runHealthWith 注入健康状态探测，避免测试访问实际端点。
func runHealthWith(probe func() string) error {
	return runHealthWithWriter(os.Stdout, probe)
}

func runHealthWithWriter(out io.Writer, probe func() string) error {
	h := probe()
	if _, err := fmt.Fprintln(out, h); err != nil {
		return err
	}
	if h == "down" {
		return errors.New("health check failed")
	}
	return nil
}

func instanceMode(inst config.Config) string {
	if inst.IsStandalone() {
		return "standalone"
	}
	if inst.IsMachineMode() {
		return "machine"
	}
	return "node"
}

func collectInstanceRows() ([]instanceRow, error) {
	return collectInstanceRowsWith(collectRowsFromMeta, collectRowsFromConfig)
}

// collectInstanceRowsWith 优先从配置读取实例列表，失败或为空时回退到元数据。
func collectInstanceRowsWith(meta, cfg func() ([]instanceRow, error)) ([]instanceRow, error) {
	rows, err := cfg()
	if err == nil && len(rows) > 0 {
		return rows, nil
	}
	return meta()
}

func collectRowsFromMeta() ([]instanceRow, error) {
	return collectRowsFromMetaAt(defaultMetaPath, systemctlState, instanceAwareHealth)
}

// collectRowsFromMetaAt 从指定元数据路径收集实例状态，并通过回调隔离服务探测。
func collectRowsFromMetaAt(path string, serviceProbe, healthProbe func() string) ([]instanceRow, error) {
	meta, err := loadInstallMeta(path)
	if err != nil {
		return nil, err
	}
	serviceStatus := serviceProbe()
	healthStatus := healthProbe()
	rows := make([]instanceRow, 0, len(meta.Instances))
	for _, inst := range meta.Instances {
		rows = append(rows, instanceRow{
			ID:      inst.ID,
			Mode:    inst.Mode,
			Panel:   inst.PanelURL,
			Target:  formatTarget(inst.NodeID, inst.MachineID),
			Service: serviceStatus,
			Health:  healthStatus,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows, nil
}

func collectRowsFromConfig() ([]instanceRow, error) {
	return collectRowsFromConfigAt(defaultConfigPath, systemctlState, instanceAwareHealth)
}

// collectRowsFromConfigAt 从指定配置路径收集实例状态，并通过回调隔离服务探测。
func collectRowsFromConfigAt(path string, serviceProbe, healthProbe func() string) ([]instanceRow, error) {
	root, err := loadWritableRootConfig(path)
	if err != nil {
		return nil, err
	}
	instances := normalizeRootInstances(root)
	serviceStatus := serviceProbe()
	healthStatus := healthProbe()
	rows := make([]instanceRow, 0, len(instances))
	for _, inst := range instances {
		id := inst.InstanceID
		if id == "" {
			if autoID, err := inst.AutoInstanceID(); err == nil {
				id = autoID
			}
		}
		mode := instanceMode(inst)
		instCopy := inst
		rows = append(rows, instanceRow{
			ID:      id,
			Mode:    mode,
			Panel:   inst.Panel.URL,
			Target:  formatTarget(intPtr(inst.Panel.NodeID), machineIDPtr(&instCopy)),
			Service: serviceStatus,
			Health:  healthStatus,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows, nil
}

func printRowsTo(out io.Writer, rows []instanceRow, output string) error {
	if output == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	}
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tMODE\tPANEL\tTARGET\tSERVICE\tHEALTH")
	for _, row := range rows {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", row.ID, row.Mode, row.Panel, row.Target, row.Service, row.Health)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err := io.WriteString(out, buf.String())
	return err
}

func systemctlState() string {
	return systemctlStateWith(serviceBackend, func(name string, args ...string) ([]byte, error) {
		return exec.Command(name, args...).CombinedOutput()
	})
}

// systemctlStateWith 注入后端检测和命令执行，供隔离测试使用。
func systemctlStateWith(backendFunc func() (string, error), run func(string, ...string) ([]byte, error)) string {
	backend, err := backendFunc()
	if err != nil {
		return "unknown"
	}
	if backend == "openrc" {
		if _, err := run("rc-service", openRCName, "status"); err == nil {
			return "active"
		}
		return "inactive"
	}
	out, err := run("systemctl", "is-active", serviceName)
	state := strings.TrimSpace(string(out))
	if state != "" {
		return state
	}
	if err != nil {
		return "unknown"
	}
	return state
}

func instanceAwareHealth() string {
	return instanceAwareHealthAt(defaultConfigPath, defaultMetaPath)
}

func configuredHealthPort(configPath, metaPath string) int {
	if root, err := loadWritableRootConfig(configPath); err == nil {
		instances := normalizeRootInstances(root)
		if len(instances) > 0 {
			return instances[0].HealthPort
		}
		return root.HealthPort
	}
	if meta, err := loadInstallMeta(metaPath); err == nil && len(meta.Instances) > 0 {
		return meta.Instances[0].HealthPort
	}
	return 0
}

// instanceAwareHealthAt 使用指定配置和元数据路径检查本地健康端点。
func instanceAwareHealthAt(configPath, metaPath string) string {
	port := configuredHealthPort(configPath, metaPath)
	if port <= 0 {
		return "disabled"
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return "down"
	}
	_ = resp.Body.Close()
	if resp.StatusCode == 200 {
		return "ok"
	}
	return "down"
}

func formatTarget(nodeID *int, machineID *int) string {
	if nodeID != nil && *nodeID > 0 {
		return fmt.Sprintf("node_id=%d", *nodeID)
	}
	if machineID != nil && *machineID > 0 {
		return fmt.Sprintf("machine_id=%d", *machineID)
	}
	return ""
}

func intPtr(v int) *int {
	if v <= 0 {
		return nil
	}
	vv := v
	return &vv
}

func latestInstanceID(instances []*config.Config) string {
	if len(instances) > 0 {
		id, _ := instances[len(instances)-1].AutoInstanceID()
		return id
	}
	return ""
}

func machineIDPtr(cfg *config.Config) *int {
	if cfg.Machine == nil || cfg.Machine.MachineID <= 0 {
		return nil
	}
	vv := cfg.Machine.MachineID
	return &vv
}
