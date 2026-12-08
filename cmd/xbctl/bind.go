package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"

	"xboard-node/internal/config"

	"github.com/urfave/cli/v3"
)

type bindDeps struct {
	root    func(string) error
	apply   func(configInitOptions, io.Writer) error
	service func(string, ...string) error
	remove  func(string, int, int, string) error
}

func defaultBindDeps() bindDeps {
	return bindDeps{
		root:    ensureRoot,
		apply:   applyConfigInit,
		service: manageService,
		remove:  removeBinding,
	}
}

func newBindCmd() *cli.Command {
	deps := defaultBindDeps()
	return &cli.Command{
		Name:     "bind",
		Usage:    "Add or remove node and machine panel bindings",
		Category: "Binding",
		Action:   parentSubcommandAction,
		Commands: []*cli.Command{
			newBindAddNodeCmd("add-node", "", deps),
			newBindAddMachineCmd("add-machine", "", deps),
			newBindRemoveCmd(deps),
			newBindRemoveNodeCmd("remove-node", "", deps),
			newBindRemoveMachineCmd("remove-machine", "", deps),
		},
	}
}

func newBindShortcutCmds() []*cli.Command {
	deps := defaultBindDeps()
	return []*cli.Command{
		newBindAddNodeCmd("bind-node", "Shortcuts", deps),
		newBindAddMachineCmd("bind-machine", "Shortcuts", deps),
		newBindRemoveNodeCmd("unbind-node", "Shortcuts", deps),
		newBindRemoveMachineCmd("unbind-machine", "Shortcuts", deps),
	}
}

func newBindAddNodeCmd(name, category string, deps bindDeps) *cli.Command {
	opts := defaultBindConfigOpts("node")
	return &cli.Command{
		Name:         name,
		Usage:        "Bind a node instance to a panel",
		Category:     category,
		ArgValidator: noArgsValidator,
		Flags:        bindCommonFlags(&opts, "node", true),
		Action: func(_ context.Context, cmd *cli.Command) error {
			if err := deps.root(cmd.Name); err != nil {
				return err
			}
			opts.healthPortSet = cmd.IsSet("health-port")
			return runBindAddOpts(opts, cmdWriter(cmd), deps)
		},
	}
}

func newBindAddMachineCmd(name, category string, deps bindDeps) *cli.Command {
	opts := defaultBindConfigOpts("machine")
	return &cli.Command{
		Name:         name,
		Usage:        "Bind a machine instance to a panel",
		Category:     category,
		ArgValidator: noArgsValidator,
		Flags:        bindCommonFlags(&opts, "machine", true),
		Action: func(_ context.Context, cmd *cli.Command) error {
			if err := deps.root(cmd.Name); err != nil {
				return err
			}
			opts.healthPortSet = cmd.IsSet("health-port")
			return runBindAddOpts(opts, cmdWriter(cmd), deps)
		},
	}
}

func newBindRemoveCmd(deps bindDeps) *cli.Command {
	return &cli.Command{
		Name:      "remove",
		Usage:     "Remove a binding by instance ID",
		ArgsUsage: "<instance-id>",
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return errors.New("usage: xbctl bind remove <instance-id>")
			}
			if err := deps.root("bind"); err != nil {
				return err
			}
			return deps.remove("", 0, 0, cmd.Args().First())
		},
	}
}

func newBindRemoveNodeCmd(name, category string, deps bindDeps) *cli.Command {
	var panel string
	var nodeID int
	return &cli.Command{
		Name:         name,
		Usage:        "Remove a node binding by panel URL and node ID",
		Category:     category,
		ArgValidator: noArgsValidator,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "panel",
				Aliases:     []string{"a", "api"},
				Usage:       "Panel base URL (alias: --api)",
				Required:    true,
				Destination: &panel,
			},
			&cli.IntFlag{
				Name:        "node-id",
				Aliases:     []string{"n"},
				Usage:       "Panel node ID",
				Required:    true,
				Destination: &nodeID,
			},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			if err := deps.root(cmd.Name); err != nil {
				return err
			}
			panel = strings.TrimSpace(panel)
			if panel == "" || nodeID <= 0 {
				return errors.New("invalid --panel or --node-id")
			}
			return deps.remove(panel, nodeID, 0, "")
		},
	}
}

func newBindRemoveMachineCmd(name, category string, deps bindDeps) *cli.Command {
	var panel string
	var machineID int
	return &cli.Command{
		Name:         name,
		Usage:        "Remove a machine binding by panel URL and machine ID",
		Category:     category,
		ArgValidator: noArgsValidator,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "panel",
				Aliases:     []string{"a", "api"},
				Usage:       "Panel base URL (alias: --api)",
				Required:    true,
				Destination: &panel,
			},
			&cli.IntFlag{
				Name:        "machine-id",
				Usage:       "Panel machine ID",
				Required:    true,
				Destination: &machineID,
			},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			if err := deps.root(cmd.Name); err != nil {
				return err
			}
			panel = strings.TrimSpace(panel)
			if panel == "" || machineID <= 0 {
				return errors.New("invalid --panel or --machine-id")
			}
			return deps.remove(panel, 0, machineID, "")
		},
	}
}

func defaultBindConfigOpts(mode string) configInitOptions {
	return configInitOptions{
		mode:           mode,
		configIn:       defaultConfigPath,
		configOut:      defaultConfigPath,
		credentialsIn:  defaultCredentialsPath,
		credentialsOut: defaultCredentialsPath,
		metaPath:       defaultMetaPath,
		installRoot:    defaultInstallRoot,
	}
}

func runBindAddOpts(opts configInitOptions, out io.Writer, deps bindDeps) error {
	if err := deps.apply(opts, out); err != nil {
		return fmt.Errorf("bind failed: %w", err)
	}
	_, _ = fmt.Fprintln(out, "Restarting service...")
	if err := deps.service("restart"); err != nil {
		return fmt.Errorf("service restart failed: %w", err)
	}
	_, _ = fmt.Fprintln(out, "Binding added successfully")
	return nil
}

// runBindAddWith 注入配置和服务操作，以便在不触碰系统服务时验证调用顺序。
func runBindAddWith(mode string, args []string, initConfig func([]string) error, service func(string, ...string) error) error {
	initArgs := []string{
		"--mode", mode,
		"--config", defaultConfigPath,
		"--output", defaultConfigPath,
		"--credentials-in", defaultCredentialsPath,
		"--credentials-out", defaultCredentialsPath,
		"--meta", defaultMetaPath,
		"--install-root", defaultInstallRoot,
	}
	initArgs = append(initArgs, args...)

	if err := initConfig(initArgs); err != nil {
		return fmt.Errorf("bind failed: %w", err)
	}
	_, _ = fmt.Fprintln(os.Stdout, "Restarting service...")
	if err := service("restart"); err != nil {
		return fmt.Errorf("service restart failed: %w", err)
	}
	_, _ = fmt.Fprintln(os.Stdout, "Binding added successfully")
	return nil
}

func parsePositiveInt(raw string, field string) (int, error) {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("invalid %s: %s", field, raw)
	}
	return value, nil
}

func normalizePanelURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return trimmed
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	return u.String()
}

func removeBinding(panelURL string, nodeID int, machineID int, instanceID string) error {
	return removeBindingAt(defaultConfigPath, defaultCredentialsPath, defaultMetaPath, manageService, panelURL, nodeID, machineID, instanceID)
}

func removeBindingAt(configPath, credentialsPath, metaPath string, svcFn func(string, ...string) error, panelURL string, nodeID int, machineID int, instanceID string) error {
	root, err := loadWritableRootConfig(configPath)
	if err != nil {
		return err
	}
	instances := normalizeRootInstances(root)
	if len(instances) == 0 {
		return errors.New("no instances configured")
	}

	targetPanel := normalizePanelURL(panelURL)
	kept := make([]config.Config, 0, len(instances))
	removed := make([]config.Config, 0, 1)
	for _, inst := range instances {
		if inst.InstanceID == "" {
			if autoID, idErr := inst.AutoInstanceID(); idErr == nil {
				inst.InstanceID = autoID
			}
		}
		if instanceID != "" {
			id, _ := inst.AutoInstanceID()
			if id == instanceID || inst.InstanceID == instanceID {
				removed = append(removed, inst)
				continue
			}
			kept = append(kept, inst)
			continue
		}

		samePanel := normalizePanelURL(inst.Panel.URL) == targetPanel
		if !samePanel {
			kept = append(kept, inst)
			continue
		}

		if machineID > 0 {
			if inst.IsMachineMode() && inst.Machine != nil && inst.Machine.MachineID == machineID {
				removed = append(removed, inst)
				continue
			}
			kept = append(kept, inst)
			continue
		}

		if nodeID > 0 && !inst.IsMachineMode() {
			if len(inst.Nodes) > 0 {
				var remainingNodes []config.NodeEntry
				var foundNode bool
				for _, entry := range inst.Nodes {
					if entry.NodeID == nodeID {
						foundNode = true
					} else {
						remainingNodes = append(remainingNodes, entry)
					}
				}
				if foundNode {
					removedEntryCfg := inst
					removedEntryCfg.Panel.NodeID = nodeID
					removed = append(removed, removedEntryCfg)
					if len(remainingNodes) > 0 {
						inst.Nodes = remainingNodes
						kept = append(kept, inst)
					}
					continue
				}
			} else if inst.Panel.NodeID == nodeID {
				removed = append(removed, inst)
				continue
			}
		}

		kept = append(kept, inst)
	}
	if len(removed) == 0 {
		if instanceID != "" {
			return fmt.Errorf("binding not found: id=%s", instanceID)
		}
		if nodeID > 0 {
			return fmt.Errorf("binding not found: panel=%s node_id=%d", panelURL, nodeID)
		}
		return fmt.Errorf("binding not found: panel=%s machine_id=%d", panelURL, machineID)
	}
	if len(kept) == 0 {
		// Last binding removed — clear legacy top-level binding too so
		// writeRootConfig / writeInstallMeta do not resurrect it.
		root.Instances = nil
		root.Config.Panel = config.PanelConfig{}
		root.Config.Machine = nil
		root.Config.Nodes = nil
		root.Config.Standalone = nil
		if err := writeRootConfig(configPath, root); err != nil {
			return err
		}
		if err := pruneCredentialKeys(credentialsPath, removed, nil); err != nil {
			return err
		}
		if err := writeInstallMeta(metaPath, root); err != nil {
			return err
		}
		if svcFn != nil {
			_ = svcFn("stop")
		}
		fmt.Printf("removed %d binding(s)\n", len(removed))
		fmt.Println("All bindings removed. Service stopped.")
		fmt.Println("Use 'xbctl bind add-node/add-machine' to add a new binding, or 'xbctl uninstall' to fully uninstall.")
		return nil
	}

	if len(root.Instances) == 0 {
		// Transitioning from legacy single-instance config: clear root.Config
		// so instance-specific settings are not promoted to global inherited defaults.
		root.Config = config.Config{}
	}
	root.Instances = kept
	// Preserve top-level shared settings (log, kernel, etc.) — instances inherit from these.
	if err := writeRootConfig(configPath, root); err != nil {
		return err
	}
	if err := pruneCredentialKeys(credentialsPath, removed, kept); err != nil {
		return err
	}
	if err := writeInstallMeta(metaPath, root); err != nil {
		return err
	}
	if svcFn != nil {
		if err := svcFn("restart"); err != nil {
			return err
		}
	}
	fmt.Printf("removed %d binding(s)\n", len(removed))
	return nil
}
