package main

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"

	"github.com/qiangli/outpost/internal/agent"
	"github.com/qiangli/outpost/internal/agent/upgrade"
)

const unixPairInstaller = "curl -fsSL https://dhnt.io/install.sh | sh"
const windowsPairInstaller = "irm https://dhnt.io/install.ps1 | iex"

func init() {
	cobra.AddTemplateFunc("outpostVersion", humanVersion)
}

func humanVersion(ctx context.Context) string {
	build := agent.ReadBuildInfo()
	latest := ""
	if !build.Dirty && semver.IsValid(build.Version) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		latest, _ = (upgrade.GitHubSource{}).LatestInstallerTag(ctx)
	}
	return formatVersion(build, latest, runtime.GOOS)
}

func formatVersion(build agent.BuildInfo, latest, goos string) string {
	version := "unreleased"
	if build.Version != "" {
		version = build.Version
		if build.Dirty {
			version += " (dirty)"
		}
	}
	details := []string{}
	if commit := build.ShortCommit(); commit != "" {
		details = append(details, commit)
	}
	if build.VCSTime != "" {
		details = append(details, build.VCSTime)
	}
	line := "outpost " + version
	if len(details) != 0 {
		line += " (" + strings.Join(details, ", ") + ")"
	}
	if !build.Dirty && semver.IsValid(build.Version) && semver.IsValid(latest) && semver.Compare(strings.TrimSuffix(build.Version, "-dev"), latest) < 0 {
		install := unixPairInstaller
		if goos == "windows" {
			install = windowsPairInstaller
		}
		line += "\nlatest: " + latest + ", upgrade: " + install
	}
	return line
}

// versionCmd emits the running CLI binary's build provenance. Two forms:
//
//   - default: the release tag, build provenance and any available upgrade
//   - --json:  the full BuildInfo struct, the same shape GET /version returns
//
// The JSON form is the stable verification probe used by `outpost upgrade`
// to confirm a candidate binary is a real outpost build before it gets
// renamed over the live one. Don't break the JSON shape without bumping
// the verification path.
func versionCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print outpost build provenance (commit, dirty flag, Go version)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if jsonOut {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(agent.ReadBuildInfo())
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), humanVersion(cmd.Context()))
			return err
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit BuildInfo as JSON (stable probe shape)")
	return cmd
}
