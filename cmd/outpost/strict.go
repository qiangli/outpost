package main

import (
	"fmt"
	"github.com/qiangli/outpost/internal/agent/conf"
	"github.com/spf13/cobra"
)

func strictCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "strict", Short: "Require a machine-issued session proof for tunnel terminal, clipboard and SSH"}
	for _, mode := range []string{"on", "off", "status"} {
		mode := mode
		cmd.AddCommand(&cobra.Command{Use: mode, Args: cobra.NoArgs, RunE: func(_ *cobra.Command, _ []string) error {
			path, err := conf.DefaultConfigPath()
			if err != nil {
				return fmt.Errorf("find outpost config: %w; check the user config directory", err)
			}
			fc, err := conf.LoadFile(path)
			if err != nil {
				return fmt.Errorf("load outpost config: %w; pair or initialize this machine first", err)
			}
			if mode != "status" {
				if mode == "on" && fc.AuthURL != "" {
					return fmt.Errorf("strict mode requires this machine's OS-password check; clear auth_url in outpost config before enabling strict mode")
				}
				fc.StrictMode = mode == "on"
				if err := conf.SaveFile(path, fc); err != nil {
					return fmt.Errorf("save strict setting: %w; check config file permissions", err)
				}
			}
			if fc.StrictMode {
				fmt.Println("strict mode: on")
			} else {
				fmt.Println("strict mode: off")
			}
			return nil
		}})
	}
	return cmd
}
