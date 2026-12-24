package cmd

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/marmotdata/marmot/internal/dockerproxy"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
)

var (
	dockerProxyConfig dockerproxy.Config
	dockerProxyLevel  string
)

var dockerProxyCmd = &cobra.Command{
	Use:   "docker-proxy",
	Short: "Let Marmot read from Docker without giving it the Docker socket",
	Long: `Runs a small filter in front of the Docker socket. Whoever controls that socket controls the
whole machine, so run this in a container of its own and mount the socket only there.

The filter passes a fixed list of calls and refuses the rest. It removes the values of
environment variables before an answer leaves it. Nobody can create a container, run a
command in one or read a file through it, at any level:

  catalog    see containers, images, networks, volumes, events and statistics, without the
             values of labels other than a few well-known ones
  read       see containers, images, networks, volumes, events, logs and statistics
  lifecycle  the same, and restart, stop and start containers

It has no sign-in, so let only Marmot reach the address it listens on. Every user of a Linux
machine can reach a container's port, so on a shared one listen on a socket.`,
	Example: `  marmot docker-proxy
  marmot docker-proxy --listen docker-proxy:2375 --level lifecycle`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		dockerProxyConfig.Level = dockerproxy.Level(dockerProxyLevel)
		dockerProxyConfig.Log = zerolog.New(os.Stderr).With().Timestamp().Logger()
		return dockerproxy.Serve(ctx, dockerProxyConfig)
	},
}

func init() {
	flags := dockerProxyCmd.Flags()
	flags.StringVar(&dockerProxyConfig.Listen, "listen", "127.0.0.1:2375", "Address to listen on, or unix:// and a path for a socket")
	flags.BoolVar(&dockerProxyConfig.AllAddresses, "all-addresses", false, "Allow --listen to name every address of this machine")
	flags.StringVar(&dockerProxyConfig.Socket, "socket", "/var/run/docker.sock", "Path of the Docker socket")
	flags.StringVar(&dockerProxyLevel, "level", string(dockerproxy.LevelRead), "Calls to allow: catalog, read or lifecycle")
	rootCmd.AddCommand(dockerProxyCmd)
}
