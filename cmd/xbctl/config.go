package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/urfave/cli/v3"
	"gopkg.in/yaml.v3"
	"xboard-node/internal/config"
)

type fileRootConfig struct {
	Log        *fileLogConfig     `yaml:"log,omitempty"`
	Kernel     *fileKernelConfig  `yaml:"kernel,omitempty"`
	Node       *fileNodeConfig    `yaml:"node,omitempty"`
	WS         *config.WSConfig   `yaml:"ws,omitempty"`
	Runtime    *fileRuntimeConfig `yaml:"runtime,omitempty"`
	Cert       *config.CertConfig `yaml:"cert,omitempty"`
	HealthPort int                `yaml:"health_port,omitempty"`
	Instances  []fileInstance     `yaml:"instances,omitempty"`
}

type fileInstance struct {
	ID         string                   `yaml:"id,omitempty"`
	Panel      filePanelConfig          `yaml:"panel"`
	Node       *fileNodeConfig          `yaml:"node,omitempty"`
	Kernel     fileKernelConfig         `yaml:"kernel"`
	Log        fileLogConfig            `yaml:"log"`
	Runtime    *fileRuntimeConfig       `yaml:"runtime,omitempty"`
	HealthPort int                      `yaml:"health_port,omitempty"`
	Machine    *fileMachineConfig       `yaml:"machine,omitempty"`
	Standalone *config.StandaloneConfig `yaml:"standalone,omitempty"`
	Cert       *config.CertConfig       `yaml:"cert,omitempty"`
	WS         *config.WSConfig         `yaml:"ws,omitempty"`
	Nodes      []config.NodeEntry       `yaml:"nodes,omitempty"`
}

type filePanelConfig struct {
	URL      string `yaml:"url"`
	Token    string `yaml:"token,omitempty"`
	TokenEnv string `yaml:"token_env,omitempty"`
	NodeID   int    `yaml:"node_id,omitempty"`
	NodeType string `yaml:"node_type,omitempty"`
}

type fileMachineConfig struct {
	MachineID int    `yaml:"machine_id"`
	Token     string `yaml:"token,omitempty"`
	TokenEnv  string `yaml:"token_env,omitempty"`
}

type fileNodeConfig struct {
	PushInterval         int `yaml:"push_interval,omitempty"`
	PullInterval         int `yaml:"pull_interval,omitempty"`
	TrackInterval        int `yaml:"track_interval,omitempty"`
	DeviceReportInterval int `yaml:"device_report_interval,omitempty"`
}

type fileKernelConfig struct {
	ConfigDir    string           `yaml:"config_dir"`
	LogLevel     string           `yaml:"log_level,omitempty"`
	CustomConfig string           `yaml:"custom_config,omitempty"`
	CustomRoute  []map[string]any `yaml:"custom_route,omitempty"`
	CustomOut    []map[string]any `yaml:"custom_outbound,omitempty"`
}

type fileLogConfig struct {
	Level  string `yaml:"level,omitempty"`
	Output string `yaml:"output,omitempty"`
}

type fileRuntimeConfig struct {
	GoMemLimit  string `yaml:"gomemlimit,omitempty"`
	GoGCPercent int    `yaml:"gogc,omitempty"`
}

type instanceSummary struct {
	ID         string `json:"id"`
	PanelURL   string `json:"panel_url"`
	Mode       string `json:"mode"`
	NodeID     *int   `json:"node_id"`
	MachineID  *int   `json:"machine_id"`
	HealthPort int    `json:"health_port"`
}

type installMeta struct {
	ConfigMode       string            `json:"config_mode"`
	Version          string            `json:"version"`
	LatestInstanceID string            `json:"latest_instance_id"`
	InstanceCount    int               `json:"instance_count"`
	Instances        []instanceSummary `json:"instances"`
	UpdatedAt        string            `json:"updated_at"`
}

type configInitOptions struct {
	configIn       string
	configOut      string
	credentialsIn  string
	credentialsOut string
	metaPath       string
	mode           string
	panelURL       string
	nodeID         int
	nodeType       string
	machineID      int
	healthPort     int
	healthPortSet  bool
	gomemlimit     string
	gogc           int
	installRoot    string
	token          string
	releaseVersion string
}

func newConfigCmd() *cli.Command {
	return &cli.Command{
		Name:     "config",
		Usage:    "Inspect and initialize xboard-node configuration",
		Category: "Configuration",
		Action:   parentSubcommandAction,
		Commands: []*cli.Command{
			newConfigInitCmd(),
			newConfigHealthPortCmd(),
		},
	}
}

func bindCommonFlags(opts *configInitOptions, mode string, requireBind bool) []cli.Flag {
	flags := []cli.Flag{
		&cli.StringFlag{
			Name:        "panel",
			Aliases:     []string{"a", "api"},
			Usage:       "Panel base URL (alias: --api)",
			Required:    requireBind,
			Destination: &opts.panelURL,
		},
		&cli.StringFlag{
			Name:        "token",
			Usage:       "Panel communication key or machine token",
			Required:    requireBind,
			Destination: &opts.token,
		},
	}
	if mode == "" || mode == "node" {
		flags = append(flags,
			&cli.IntFlag{
				Name:        "node-id",
				Usage:       "Panel node ID",
				Required:    requireBind,
				Destination: &opts.nodeID,
			},
			&cli.StringFlag{
				Name:        "node-type",
				Usage:       "Node protocol type hint",
				Destination: &opts.nodeType,
			},
		)
	}
	if mode == "" || mode == "machine" {
		flags = append(flags, &cli.IntFlag{
			Name:        "machine-id",
			Usage:       "Panel machine ID",
			Required:    requireBind,
			Destination: &opts.machineID,
		})
	}
	flags = append(flags,
		&cli.IntFlag{
			Name:        "health-port",
			Usage:       "Health endpoint port (0 disables)",
			Destination: &opts.healthPort,
		},
		&cli.StringFlag{
			Name:        "gomemlimit",
			Usage:       "Go memory limit (e.g. 256MiB)",
			Destination: &opts.gomemlimit,
		},
		&cli.IntFlag{
			Name:        "gogc",
			Usage:       "Go GC percentage",
			Destination: &opts.gogc,
		},
	)
	return flags
}

func newConfigInitCmd() *cli.Command {
	var opts configInitOptions
	flags := []cli.Flag{
		&cli.StringFlag{Name: "config", Usage: "Input config file path", Destination: &opts.configIn},
		&cli.StringFlag{Name: "output", Usage: "Output config file path", Destination: &opts.configOut},
		&cli.StringFlag{Name: "credentials-in", Usage: "Input credentials.env file path", Destination: &opts.credentialsIn},
		&cli.StringFlag{Name: "credentials-out", Usage: "Output credentials.env file path", Destination: &opts.credentialsOut},
		&cli.StringFlag{Name: "meta", Usage: "install-meta.json path", Destination: &opts.metaPath},
		&cli.StringFlag{Name: "mode", Usage: "Instance mode (node or machine)", Destination: &opts.mode},
		&cli.StringFlag{Name: "install-root", Usage: "Install root directory", Destination: &opts.installRoot},
		&cli.StringFlag{Name: "version", Usage: "Release version to record in metadata", Destination: &opts.releaseVersion},
	}
	flags = append(flags, bindCommonFlags(&opts, "", false)...)

	return &cli.Command{
		Name:         "init",
		Usage:        "Initialize or merge an instance into config.yml",
		ArgValidator: noArgsValidator,
		Flags:        flags,
		Action: func(_ context.Context, cmd *cli.Command) error {
			opts.healthPortSet = cmd.IsSet("health-port")
			return applyConfigInit(opts, cmdWriter(cmd))
		},
	}
}

func newConfigHealthPortCmd() *cli.Command {
	cfgPath := defaultConfigPath
	return &cli.Command{
		Name:         "health-port",
		Usage:        "Print the configured health endpoint port",
		ArgValidator: noArgsValidator,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "config",
				Aliases:     []string{"c"},
				Value:       defaultConfigPath,
				Usage:       "Config file path",
				Destination: &cfgPath,
			},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			return runConfigHealthPortAt(cfgPath, cmdWriter(cmd))
		},
	}
}

func runConfigInit(args []string) error {
	return executeStandaloneCmd(newConfigInitCmd(), args)
}

func runConfigHealthPort(args []string) error {
	return executeStandaloneCmd(newConfigHealthPortCmd(), args)
}

func runConfigHealthPortAt(cfgPath string, out io.Writer) error {
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil // file not found -> no health port
	}
	root := &config.RootConfig{}
	if err := yaml.Unmarshal(data, root); err != nil {
		return nil
	}
	// 主程序只为第一个实例启动健康检查，顶层端口不向实例继承。
	port := root.Config.HealthPort
	if len(root.Instances) > 0 {
		port = root.Instances[0].HealthPort
	}
	_, err = fmt.Fprintln(out, port)
	return err
}

// applyConfigInit generates/merges an instance into config.yml, writes
// credentials.env and install-meta.json, and emits INSTANCE_ID/ENV_KEY lines.
func applyConfigInit(opts configInitOptions, out io.Writer) error {
	// 在写入任何文件前校验凭据，避免绑定失败后配置已经改变。
	if strings.ContainsAny(opts.token, "\r\n\x00") {
		return errors.New("credential value contains a newline or NUL")
	}
	token := strings.TrimSpace(opts.token)
	panelURL := strings.TrimSpace(opts.panelURL)
	if opts.mode == "" {
		return errors.New("--mode is required (node or machine)")
	}
	if opts.mode != "node" && opts.mode != "machine" {
		return fmt.Errorf("unsupported --mode: %s (must be node or machine)", opts.mode)
	}
	if panelURL == "" {
		return errors.New("--panel is required")
	}
	if token == "" {
		return errors.New("--token is required")
	}
	if opts.mode == "node" && opts.nodeID <= 0 {
		return errors.New("--node-id is required for node mode")
	}
	if opts.mode == "machine" && opts.machineID <= 0 {
		return errors.New("--machine-id is required for machine mode")
	}

	inst := config.Config{
		Panel: config.PanelConfig{URL: panelURL},
		Kernel: config.KernelConfig{
			LogLevel: "warn",
		},
		Log:        config.LogConfig{Level: "info", Output: "stdout"},
		HealthPort: opts.healthPort,
	}

	if opts.mode == "machine" {
		inst.Machine = &config.MachineConfig{MachineID: opts.machineID}
	} else {
		inst.Panel.NodeID = opts.nodeID
		if opts.nodeType != "" {
			inst.Panel.NodeType = opts.nodeType
		}
	}

	instanceID, err := inst.AutoInstanceID()
	if err != nil {
		return fmt.Errorf("generate instance ID: %w", err)
	}
	inst.InstanceID = instanceID

	installRoot := opts.installRoot
	if installRoot == "" {
		installRoot = defaultInstallRoot
	}
	inst.Kernel.ConfigDir = filepath.Join(installRoot, "instances", instanceID)

	envKey := "INSTANCE_" + sanitizeEnvKey(instanceID)
	if opts.mode == "machine" {
		envKey += "_MACHINE_TOKEN"
		inst.Machine.TokenEnv = envKey
	} else {
		envKey += "_API_KEY"
		inst.Panel.TokenEnv = envKey
	}

	if opts.gomemlimit != "" {
		inst.Runtime.GoMemLimit = opts.gomemlimit
	}
	if opts.gogc > 0 {
		inst.Runtime.GoGCPercent = opts.gogc
	}

	// Load existing config (if any). Fail on parse/IO errors instead of
	// silently overwriting an existing config.yml and destroying prior instances.
	root := &config.RootConfig{}
	hasExisting := false
	wasLegacySingle := false
	if opts.configIn != "" {
		loaded, loadErr := loadWritableRootConfig(opts.configIn)
		if loadErr != nil {
			if !errors.Is(loadErr, os.ErrNotExist) {
				return fmt.Errorf("load existing config %s: %w", opts.configIn, loadErr)
			}
		} else {
			root = loaded
			wasLegacySingle = len(root.Instances) == 0 && (root.Config.Panel.URL != "" || root.Config.IsStandalone())
			hasExisting = len(root.Instances) > 0 || wasLegacySingle
		}
	}

	var instances []config.Config
	if hasExisting {
		instances = normalizeRootInstances(root)
		if wasLegacySingle {
			// Clear root.Config after moving legacy single-instance settings into
			// instances[0] so they don't leak into top-level inherited defaults.
			root.Config = config.Config{}
		}
		seen := make(map[string]bool)
		deduped := make([]config.Config, 0, len(instances))
		for _, existing := range instances {
			autoID, idErr := existing.AutoInstanceID()
			if idErr == nil && autoID != "" {
				existing.InstanceID = autoID
			}
			id := existing.InstanceID
			if id != "" && seen[id] {
				continue
			}
			if id != "" {
				seen[id] = true
			}
			deduped = append(deduped, existing)
		}
		instances = deduped
	} else if !opts.healthPortSet && inst.HealthPort == 0 && root.Config.HealthPort > 0 {
		inst.HealthPort = root.Config.HealthPort
	}

	replaced := false
	for i, existing := range instances {
		if existing.InstanceID == instanceID {
			if i == 0 && !opts.healthPortSet {
				inst.HealthPort = existing.HealthPort
			} else if i > 0 {
				inst.HealthPort = 0
			}
			// Preserve per-instance tuning/cert/kernel overrides across re-binds.
			inst.Node = existing.Node
			inst.WS = existing.WS
			inst.Runtime = existing.Runtime
			inst.Cert = existing.Cert
			inst.Standalone = existing.Standalone
			inst.Nodes = existing.Nodes
			inst.Kernel = existing.Kernel
			if inst.Kernel.LogLevel == "" {
				inst.Kernel.LogLevel = "warn"
			}
			instances[i] = inst
			replaced = true
			break
		}
	}
	if !replaced {
		// xboard-node serves /healthz on instances[0].HealthPort only; clear
		// health_port when appending a subsequent instance (even if instances[0] disabled it).
		if len(instances) > 0 {
			inst.HealthPort = 0
		}
		instances = append(instances, inst)
	}
	root.Instances = instances

	configOut := opts.configOut
	if configOut == "" {
		configOut = opts.configIn
	}
	if configOut == "" {
		return errors.New("--output (or --config) is required")
	}
	if err := writeRootConfig(configOut, root); err != nil {
		return err
	}

	if opts.credentialsOut != "" {
		if err := mergeCredentials(opts.credentialsIn, opts.credentialsOut, envKey, token); err != nil {
			return err
		}
	}

	if opts.metaPath != "" {
		if err := writeInstallMetaVersioned(opts.metaPath, root, opts.releaseVersion, instanceID); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintf(out, "INSTANCE_ID=%s\n", instanceID); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "ENV_KEY=%s\n", envKey)
	return err
}

func loadInstallMeta(path string) (*installMeta, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	meta := &installMeta{}
	if err := json.Unmarshal(data, meta); err != nil {
		return nil, fmt.Errorf("parse install meta: %w", err)
	}
	return meta, nil
}

func loadWritableRootConfig(path string) (*config.RootConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file: %w", err)
	}
	rc := &config.RootConfig{}
	if err := yaml.Unmarshal(data, rc); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if len(rc.Instances) == 0 {
		legacy := &config.Config{}
		if err := yaml.Unmarshal(data, legacy); err != nil {
			return nil, fmt.Errorf("parse legacy config: %w", err)
		}
		rc.Config = *legacy
	}
	return rc, nil
}

func normalizeRootInstances(root *config.RootConfig) []config.Config {
	if len(root.Instances) > 0 {
		return append([]config.Config(nil), root.Instances...)
	}
	// Only treat legacy single-config mode if the embedded Config is valid
	if root.Config.Panel.URL != "" || root.Config.IsStandalone() {
		return []config.Config{root.Config}
	}
	return nil
}

func hasWSConfig(ws config.WSConfig) bool {
	return ws.StatusInterval != 0 || ws.HandshakeTimeout != 0 || ws.BackoffInitial != 0 || ws.BackoffMax != 0 || ws.DiscoveryInterval != 0
}

func hasCertConfig(c config.CertConfig) bool {
	return c.CertMode != "" || c.Domain != "" || c.Email != "" ||
		c.CertFile != "" || c.KeyFile != "" || c.CertDir != "" ||
		c.CertContent != "" || c.KeyContent != "" ||
		c.DNSProvider != "" || len(c.DNSEnv) > 0 ||
		c.HTTPPort != 0 || c.AutoTLS || c.ACMEStorageDir != ""
}

func hasKernelConfig(k config.KernelConfig) bool {
	return k.LogLevel != "" ||
		k.CustomConfig != "" || len(k.CustomRoute) > 0 || len(k.CustomOutbound) > 0
}

func writeRootConfig(path string, root *config.RootConfig) error {
	instances := root.Instances
	if len(instances) == 0 && (root.Config.Panel.URL != "" || root.Config.IsStandalone()) {
		instances = []config.Config{root.Config}
	}
	out := fileRootConfig{
		HealthPort: root.Config.HealthPort,
		Instances:  make([]fileInstance, 0, len(instances)),
	}

	// Preserve top-level shared settings so instances can inherit them.
	p := &root.Config
	if p.Log.Level != "" || p.Log.Output != "" {
		out.Log = &fileLogConfig{Level: p.Log.Level, Output: p.Log.Output}
	}
	if hasKernelConfig(p.Kernel) {
		out.Kernel = &fileKernelConfig{
			LogLevel:     p.Kernel.LogLevel,
			CustomConfig: p.Kernel.CustomConfig,
			CustomRoute:  p.Kernel.CustomRoute,
			CustomOut:    p.Kernel.CustomOutbound,
		}
	}
	if p.Node.PushInterval != 0 || p.Node.PullInterval != 0 || p.Node.TrackInterval != 0 || p.Node.DeviceReportInterval != 0 {
		out.Node = &fileNodeConfig{
			PushInterval:         p.Node.PushInterval,
			PullInterval:         p.Node.PullInterval,
			TrackInterval:        p.Node.TrackInterval,
			DeviceReportInterval: p.Node.DeviceReportInterval,
		}
	}
	if p.Runtime.GoMemLimit != "" || p.Runtime.GoGCPercent != 0 {
		out.Runtime = &fileRuntimeConfig{GoMemLimit: p.Runtime.GoMemLimit, GoGCPercent: p.Runtime.GoGCPercent}
	}
	if hasWSConfig(p.WS) {
		wsCopy := p.WS
		out.WS = &wsCopy
	}
	if hasCertConfig(p.Cert) {
		certCopy := p.Cert
		out.Cert = &certCopy
	}

	for _, inst := range instances {
		fi := fileInstance{
			ID: inst.InstanceID,
			Panel: filePanelConfig{
				URL:      inst.Panel.URL,
				Token:    inst.Panel.Token,
				TokenEnv: inst.Panel.TokenEnv,
				NodeID:   inst.Panel.NodeID,
				NodeType: inst.Panel.NodeType,
			},
			Kernel: fileKernelConfig{
				ConfigDir:    inst.Kernel.ConfigDir,
				LogLevel:     inst.Kernel.LogLevel,
				CustomConfig: inst.Kernel.CustomConfig,
				CustomRoute:  inst.Kernel.CustomRoute,
				CustomOut:    inst.Kernel.CustomOutbound,
			},
			Log: fileLogConfig{
				Level:  inst.Log.Level,
				Output: inst.Log.Output,
			},
			HealthPort: inst.HealthPort,
			Standalone: inst.Standalone,
		}
		if inst.Node.PushInterval != 0 || inst.Node.PullInterval != 0 || inst.Node.TrackInterval != 0 || inst.Node.DeviceReportInterval != 0 {
			fi.Node = &fileNodeConfig{
				PushInterval:         inst.Node.PushInterval,
				PullInterval:         inst.Node.PullInterval,
				TrackInterval:        inst.Node.TrackInterval,
				DeviceReportInterval: inst.Node.DeviceReportInterval,
			}
		}
		if inst.Runtime.GoMemLimit != "" || inst.Runtime.GoGCPercent != 0 {
			fi.Runtime = &fileRuntimeConfig{
				GoMemLimit:  inst.Runtime.GoMemLimit,
				GoGCPercent: inst.Runtime.GoGCPercent,
			}
		}
		if inst.IsMachineMode() && inst.Machine != nil {
			fi.Machine = &fileMachineConfig{
				MachineID: inst.Machine.MachineID,
				Token:     inst.Machine.Token,
				TokenEnv:  inst.Machine.TokenEnv,
			}
			fi.Panel.NodeID = 0
			fi.Panel.NodeType = ""
		}
		if hasCertConfig(inst.Cert) {
			certCopy := inst.Cert
			fi.Cert = &certCopy
		}
		if hasWSConfig(inst.WS) {
			wsCopy := inst.WS
			fi.WS = &wsCopy
		}
		if len(inst.Nodes) > 0 {
			fi.Nodes = inst.Nodes
		}
		out.Instances = append(out.Instances, fi)
	}
	data, err := yaml.Marshal(&out)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*.yml.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	cleanupTmp = false
	return nil
}

func pruneCredentialKeys(path string, removed []config.Config, remaining []config.Config) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read credentials: %w", err)
	}
	stillUsed := map[string]struct{}{}
	for _, inst := range remaining {
		if env := strings.TrimSpace(inst.Panel.TokenEnv); env != "" {
			stillUsed[env] = struct{}{}
		}
		if inst.Machine != nil {
			if env := strings.TrimSpace(inst.Machine.TokenEnv); env != "" {
				stillUsed[env] = struct{}{}
			}
		}
	}
	removeKeys := map[string]struct{}{}
	for _, inst := range removed {
		if env := strings.TrimSpace(inst.Panel.TokenEnv); env != "" {
			if _, keep := stillUsed[env]; !keep {
				removeKeys[env] = struct{}{}
			}
		}
		if inst.Machine != nil {
			if env := strings.TrimSpace(inst.Machine.TokenEnv); env != "" {
				if _, keep := stillUsed[env]; !keep {
					removeKeys[env] = struct{}{}
				}
			}
		}
	}
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		key := trimmed
		if before, _, ok := strings.Cut(trimmed, "="); ok {
			key = before
		}
		if _, ok := removeKeys[key]; ok {
			continue
		}
		kept = append(kept, line)
	}
	output := strings.Join(kept, "\n")
	if output != "" {
		output += "\n"
	}
	return os.WriteFile(path, []byte(output), 0o600)
}

// mergeCredentials reads existing key=value credentials, adds/replaces
// the given key, and writes the result preserving insertion order.
func mergeCredentials(srcPath, dstPath, key, value string) error {
	if strings.ContainsAny(value, "\r\n\x00") {
		return errors.New("credential value contains a newline or NUL")
	}
	entries := make(map[string]string)
	var order []string
	if srcPath != "" {
		data, err := os.ReadFile(srcPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("read credentials %s: %w", srcPath, err)
			}
		} else {
			for raw := range strings.SplitSeq(string(data), "\n") {
				line := strings.TrimSuffix(raw, "\r")
				if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
					continue
				}
				k, v, _ := strings.Cut(line, "=")
				if _, exists := entries[k]; !exists {
					order = append(order, k)
				}
				entries[k] = v
			}
		}
	}
	if _, exists := entries[key]; !exists {
		order = append(order, key)
	}
	entries[key] = value

	var buf strings.Builder
	for _, k := range order {
		_, _ = fmt.Fprintf(&buf, "%s=%s\n", k, entries[k])
	}
	return os.WriteFile(dstPath, []byte(buf.String()), 0o600)
}

func writeInstallMeta(path string, root *config.RootConfig) error {
	ver := "unknown"
	if meta, err := loadInstallMeta(path); err == nil && strings.TrimSpace(meta.Version) != "" {
		ver = meta.Version
	}
	return writeInstallMetaVersioned(path, root, ver, "")
}

// writeInstallMetaVersioned writes install-meta.json with an explicit
// version and latest-instance-ID. When latestID is empty, the last
// instance in the config is used (backward compat with writeInstallMeta).
func writeInstallMetaVersioned(path string, root *config.RootConfig, ver, latestID string) error {
	ver = strings.TrimSpace(ver)
	if ver == "" {
		if meta, err := loadInstallMeta(path); err == nil && strings.TrimSpace(meta.Version) != "" {
			ver = strings.TrimSpace(meta.Version)
		} else {
			ver = "unknown"
		}
	}
	instances := normalizeRootInstances(root)
	items := make([]instanceSummary, 0, len(instances))
	autoLatest := ""
	for _, inst := range instances {
		id, err := inst.AutoInstanceID()
		if err != nil {
			return err
		}
		autoLatest = id
		item := instanceSummary{
			ID:         id,
			PanelURL:   inst.Panel.URL,
			Mode:       instanceMode(inst),
			NodeID:     intPtr(inst.Panel.NodeID),
			MachineID:  machineIDPtr(&inst),
			HealthPort: inst.HealthPort,
		}
		if item.Mode == "machine" {
			item.NodeID = nil
		}
		items = append(items, item)
	}
	if latestID == "" {
		latestID = autoLatest
	}
	meta := installMeta{
		ConfigMode:       "instances",
		Version:          ver,
		LatestInstanceID: latestID,
		InstanceCount:    len(items),
		Instances:        items,
		UpdatedAt:        time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal install meta: %w", err)
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}

// sanitizeEnvKey ensures the string contains only alphanumeric characters and underscores,
// converting all other runes (e.g. hyphens, commas, colons) to underscores.
func sanitizeEnvKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(unicode.ToUpper(r))
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}
