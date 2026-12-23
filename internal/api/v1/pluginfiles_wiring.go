package v1

import (
	"github.com/marmotdata/marmot/internal/core/pluginfiles"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/pkg/config"
)

// guardPluginFiles limits the local files the server's plugins may be
// pointed at to the paths an admin allowed. The in-cluster Kubernetes service
// account is not among them: the Kubernetes plugin finds it itself and needs
// no path.
func guardPluginFiles(cfg *config.Config) {
	plugin.SetFileGuard(pluginfiles.Policy{Allowed: cfg.Plugins.AllowedFilePaths, Denied: cfg.Server.EncryptionKeyFile}.CheckConfig)
}
