package assistant

import "github.com/bdatdo0601/fleet/internal/assistant/vault"

func cleanGitEnv() []string {
	return vault.CleanGitEnv()
}
