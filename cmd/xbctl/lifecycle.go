package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
)

func newServiceCmd() *cli.Command {
	cmds := make([]*cli.Command, 0, 7)
	for _, action := range []string{"status", "start", "stop", "restart", "enable", "disable"} {
		cmds = append(cmds, newServiceActionCmd(action, ""))
	}
	cmds = append(cmds, newServiceActionCmd("logs", "", "log"))

	return &cli.Command{
		Name:     "service",
		Usage:    "Manage the xboard-node system service",
		Category: "Service Management",
		Action:   parentSubcommandAction,
		Commands: cmds,
	}
}

func newServiceShortcutCmds() []*cli.Command {
	cmds := make([]*cli.Command, 0, 6)
	for _, action := range []string{"start", "stop", "restart", "enable", "disable"} {
		cmds = append(cmds, newServiceActionCmd(action, "Shortcuts"))
	}
	cmds = append(cmds, newServiceActionCmd("logs", "Shortcuts", "log"))
	return cmds
}

func newServiceActionCmd(action, category string, aliases ...string) *cli.Command {
	usage := fmt.Sprintf("Run service %s (xboard-node)", action)
	if action == "logs" {
		usage = "Follow or inspect xboard-node service logs"
	}
	return &cli.Command{
		Name:            action,
		Aliases:         aliases,
		Usage:           usage,
		ArgsUsage:       "[flags...]",
		Category:        category,
		SkipFlagParsing: true,
		Action: func(_ context.Context, cmd *cli.Command) error {
			args := cmd.Args().Slice()
			if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
				return cli.ShowSubcommandHelp(cmd)
			}
			return manageService(action, args...)
		},
	}
}

func newUpgradeCmd() *cli.Command {
	return newUpgradeCmdWith(defaultUpgradeDeps(ensureRoot, runtime.GOARCH))
}

func newUpgradeCmdWith(deps upgradeDeps) *cli.Command {
	targetVersion := "latest"
	return &cli.Command{
		Name:         "upgrade",
		Usage:        "Upgrade xboard-node and xbctl binaries in place",
		Category:     "Lifecycle",
		ArgValidator: noArgsValidator,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "version",
				Aliases:     []string{"v"},
				Value:       "latest",
				Usage:       "Target release tag (e.g. v3.0.0) or 'latest'",
				Destination: &targetVersion,
			},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			return runUpgradeExec(strings.TrimSpace(targetVersion), cmdWriter(cmd), deps)
		},
	}
}

func defaultUpgradeDeps(root func(string) error, arch string) upgradeDeps {
	return upgradeDeps{
		root: root, arch: arch, binaryPath: defaultBinaryPath, cliPath: defaultCLIPath,
		symlinkPath: "/usr/bin/xbctl", download: downloadFile, rename: os.Rename,
		service: func(action string) error { return manageService(action) },
		command: func(path string, args ...string) ([]byte, error) { return exec.Command(path, args...).CombinedOutput() },
		updateMeta: func(version string) {
			if cfgRoot, err := loadWritableRootConfig(defaultConfigPath); err == nil {
				instances, _ := cfgRoot.NormalizeInstances()
				writeInstallMetaVersioned(defaultMetaPath, cfgRoot, version, latestInstanceID(instances))
			}
		},
	}
}

// runUpgradeWith 注入权限检查和架构，使前置拒绝无需访问系统资源。
func runUpgradeWith(args []string, root func(string) error, arch string) error {
	return runUpgradeWithDeps(args, defaultUpgradeDeps(root, arch))
}

// runUpgradeWithDeps executes the upgrade command using injected dependencies.
func runUpgradeWithDeps(args []string, deps upgradeDeps) error {
	return executeStandaloneCmd(newUpgradeCmdWith(deps), args)
}

// upgradeDeps 将升级的外部副作用限制在显式依赖内。
type upgradeDeps struct {
	root                             func(string) error
	arch                             string
	binaryPath, cliPath, symlinkPath string
	download                         func(string, string) error
	rename                           func(string, string) error
	service                          func(string) error
	command                          func(string, ...string) ([]byte, error)
	updateMeta                       func(string)
}

func runUpgradeExec(targetVersion string, out io.Writer, deps upgradeDeps) error {
	if err := deps.root("upgrade"); err != nil {
		return err
	}
	if targetVersion == "" {
		targetVersion = "latest"
	}
	if deps.arch != "amd64" && deps.arch != "arm64" {
		return fmt.Errorf("unsupported architecture: %s", deps.arch)
	}

	_, _ = fmt.Fprintln(out, "Starting upgrade...")

	binaryDir := filepath.Dir(deps.binaryPath)
	cliDir := filepath.Dir(deps.cliPath)
	newBinary := filepath.Join(binaryDir, ".xboard-node.new")
	newCLI := filepath.Join(cliDir, ".xbctl.new")

	binaryURL := resolveDownloadURL(fmt.Sprintf("xboard-node-linux-%s", deps.arch), targetVersion)
	cliURL := resolveDownloadURL(fmt.Sprintf("xbctl-linux-%s", deps.arch), targetVersion)

	_, _ = fmt.Fprintf(out, "Downloading %s...\n", binaryURL)
	if err := deps.download(binaryURL, newBinary); err != nil {
		return fmt.Errorf("download binary: %w", err)
	}

	_, _ = fmt.Fprintf(out, "Downloading %s...\n", cliURL)
	if err := deps.download(cliURL, newCLI); err != nil {
		_ = os.Remove(newBinary)
		return fmt.Errorf("download xbctl: %w", err)
	}

	if err := os.Chmod(newBinary, 0o755); err != nil {
		return cleanupFiles(newBinary, newCLI, fmt.Errorf("chmod binary: %w", err))
	}
	if err := os.Chmod(newCLI, 0o755); err != nil {
		return cleanupFiles(newBinary, newCLI, fmt.Errorf("chmod xbctl: %w", err))
	}

	// Validate downloaded binaries
	if cmdOut, err := deps.command(newBinary, "-v"); err != nil {
		return cleanupFiles(newBinary, newCLI, fmt.Errorf("binary version check failed: %s", string(cmdOut)))
	}
	if cmdOut, err := deps.command(newCLI, "version"); err != nil {
		return cleanupFiles(newBinary, newCLI, fmt.Errorf("xbctl version check failed: %s", string(cmdOut)))
	}

	backupBinary := deps.binaryPath + ".bak"
	backupCLI := deps.cliPath + ".bak"
	if fileExists(deps.binaryPath) {
		if err := copyFile(deps.binaryPath, backupBinary); err != nil {
			return cleanupFiles(newBinary, newCLI, fmt.Errorf("backup binary: %w", err))
		}
	}
	if fileExists(deps.cliPath) {
		if err := copyFile(deps.cliPath, backupCLI); err != nil {
			return cleanupFiles(newBinary, newCLI, fmt.Errorf("backup xbctl: %w", err))
		}
	}

	// Atomic rename
	if err := deps.rename(newBinary, deps.binaryPath); err != nil {
		return cleanupFiles(newBinary, newCLI, fmt.Errorf("replace binary: %w", err))
	}
	if err := deps.rename(newCLI, deps.cliPath); err != nil {
		if fileExists(backupBinary) {
			_ = deps.rename(backupBinary, deps.binaryPath)
		}
		_ = os.Remove(newCLI)
		return fmt.Errorf("replace xbctl: %w", err)
	}

	// Recreate /usr/bin/xbctl symlink
	_ = os.Remove(deps.symlinkPath)
	if err := os.Symlink(deps.cliPath, deps.symlinkPath); err != nil {
		_, _ = fmt.Fprintf(out, "Warning: create symlink %s failed: %v\n", deps.symlinkPath, err)
	}

	// Restart service
	_, _ = fmt.Fprintln(out, "Restarting service...")
	if err := deps.service("reload"); err != nil {
		_, _ = fmt.Fprintf(out, "Warning: service reload failed: %v\n", err)
	}
	if err := deps.service("restart"); err != nil {
		_, _ = fmt.Fprintln(out, "Restart failed, rolling back...")
		rollbackOK := true
		if fileExists(backupBinary) {
			if e := deps.rename(backupBinary, deps.binaryPath); e != nil {
				_, _ = fmt.Fprintf(out, "Warning: rollback binary failed: %v\n", e)
				rollbackOK = false
			}
		}
		if fileExists(backupCLI) {
			if e := deps.rename(backupCLI, deps.cliPath); e != nil {
				_, _ = fmt.Fprintf(out, "Warning: rollback xbctl failed: %v\n", e)
				rollbackOK = false
			}
		}
		if err := deps.service("reload"); err != nil {
			_, _ = fmt.Fprintf(out, "Warning: rollback service reload failed: %v\n", err)
		}
		if e := deps.service("restart"); e != nil {
			return fmt.Errorf("upgrade and rollback restart both failed: %w", e)
		}
		if rollbackOK {
			return errors.New("upgrade failed: service restart failed, rolled back successfully")
		}
		return errors.New("upgrade failed: partial rollback, check binary state manually")
	}

	_ = os.Remove(backupBinary)
	_ = os.Remove(backupCLI)

	newVer := "unknown"
	if verOut, err := deps.command(deps.binaryPath, "-v"); err == nil {
		fields := strings.Fields(string(verOut))
		if len(fields) >= 2 {
			newVer = fields[1]
		} else {
			newVer = strings.TrimSpace(string(verOut))
		}
	}
	deps.updateMeta(newVer)

	_, _ = fmt.Fprintf(out, "Upgrade complete (version: %s)\n", newVer)
	return nil
}

func newUninstallCmd() *cli.Command {
	return newUninstallCmdWith(ensureRoot, func() string {
		var answer string
		_, _ = fmt.Scanln(&answer)
		return answer
	})
}

func newUninstallCmdWith(root func(string) error, confirm func() string) *cli.Command {
	var purge, yes bool
	return &cli.Command{
		Name:         "uninstall",
		Usage:        "Remove xboard-node service and binaries",
		Category:     "Lifecycle",
		ArgValidator: noArgsValidator,
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:        "purge",
				Usage:       "Also remove /etc/xboard-node configuration directory",
				Destination: &purge,
			},
			&cli.BoolFlag{
				Name:        "yes",
				Aliases:     []string{"y"},
				Usage:       "Skip confirmation prompt",
				Destination: &yes,
			},
		},
		Action: func(_ context.Context, cmd *cli.Command) error {
			return runUninstallExec(purge, yes, cmdWriter(cmd), root, confirm)
		},
	}
}

// runUninstallWith executes the uninstall command using injected root check and prompt.
func runUninstallWith(args []string, root func(string) error, confirm func() string) error {
	return executeStandaloneCmd(newUninstallCmdWith(root, confirm), args)
}

func runUninstallExec(purge, yes bool, out io.Writer, root func(string) error, confirm func() string) error {
	if err := root("uninstall"); err != nil {
		return err
	}
	if !yes {
		_, _ = fmt.Fprint(out, "Proceed with uninstall? [y/N]: ")
		answer := confirm()
		if answer != "y" && answer != "Y" {
			_, _ = fmt.Fprintln(out, "Uninstall cancelled")
			return nil
		}
	}
	return uninstallFiles(purge, uninstallDeps{
		servicePath: serviceFilePath, openRCPath: openRCPath,
		binaryPaths: []string{defaultBinaryPath, defaultCLIPath, "/usr/bin/xbctl"},
		installRoot: defaultInstallRoot, metaPath: defaultMetaPath,
		backend: serviceBackend, exists: fileExists,
		manage: func(action string) error { return manageService(action) },
		remove: os.Remove, removeAll: os.RemoveAll,
	})
}

// uninstallDeps 将卸载的系统操作和路径隔离，生产环境使用原有实现。
type uninstallDeps struct {
	servicePath, openRCPath, installRoot, metaPath string
	binaryPaths                                    []string
	backend                                        func() (string, error)
	exists                                         func(string) bool
	manage                                         func(string) error
	remove                                         func(string) error
	removeAll                                      func(string) error
}

// uninstallFiles 执行已确认的卸载，并保留非致命错误的警告行为。
func uninstallFiles(purge bool, deps uninstallDeps) error {
	var warnings []string
	path := deps.servicePath
	if backend, err := deps.backend(); err == nil && backend == "openrc" {
		path = deps.openRCPath
	}
	if deps.exists(path) {
		if err := deps.manage("stop"); err != nil {
			warnings = append(warnings, fmt.Sprintf("stop service: %v", err))
		}
		if err := deps.manage("disable"); err != nil {
			warnings = append(warnings, fmt.Sprintf("disable service: %v", err))
		}
		if err := deps.remove(path); err != nil {
			warnings = append(warnings, fmt.Sprintf("remove service file: %v", err))
		}
		_ = deps.manage("reload")
	}

	for _, p := range deps.binaryPaths {
		if err := deps.remove(p); err != nil && !os.IsNotExist(err) {
			warnings = append(warnings, fmt.Sprintf("remove %s: %v", p, err))
		}
	}

	if purge {
		if err := deps.removeAll(deps.installRoot); err != nil {
			warnings = append(warnings, fmt.Sprintf("remove %s: %v", deps.installRoot, err))
		} else {
			fmt.Printf("Removed %s\n", deps.installRoot)
		}
	} else {
		_ = deps.remove(deps.metaPath)
		fmt.Printf("Config preserved under %s\n", deps.installRoot)
	}

	if len(warnings) > 0 {
		fmt.Println("Uninstall completed with warnings:")
		for _, w := range warnings {
			fmt.Printf("  - %s\n", w)
		}
		return nil
	}

	fmt.Println("Uninstall complete")
	return nil
}

func ensureRoot(cmd string) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("%s requires root privileges; run with sudo", cmd)
	}
	return nil
}

func resolveDownloadURL(artifact, version string) string {
	if version == "latest" {
		return downloadBase + "/latest/download/" + artifact
	}
	return downloadBase + "/download/" + version + "/" + artifact
}

func downloadFile(url, dest string) error {
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(dest)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dest)
		return closeErr
	}
	return nil
}

func cleanupFiles(a, b string, err error) error {
	_ = os.Remove(a)
	_ = os.Remove(b)
	return err
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o755)
}

func runCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	return cmd.Run()
}
