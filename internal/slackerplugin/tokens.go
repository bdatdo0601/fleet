package slackerplugin

import (
	"maps"
	"os"
	"sort"
	"strings"
)

func profileEnvPrefix(profile string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(profile)) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// LoadTokensFromEnv resolves profile-prefixed Slack secrets injected by Fleet plugin supervisor.
// When FLEET_SECRET_PROFILES is set, it reads <PROFILE>_APP_TOKEN, <PROFILE>_USER_TOKEN,
// <PROFILE>_BOT_TOKEN, and <PROFILE>_SIGNING_SECRET per profile.
// Otherwise it falls back to bare env vars under the "default" profile.
func LoadTokensFromEnv(getenv func(string) string) map[string]AccountTokens {
	if getenv == nil {
		getenv = os.Getenv
	}
	out := make(map[string]AccountTokens)
	rawProfiles := strings.TrimSpace(getenv("FLEET_SECRET_PROFILES"))
	if rawProfiles != "" {
		for part := range strings.SplitSeq(rawProfiles, ",") {
			id, err := NormalizeAccountID(part)
			if err != nil {
				continue
			}
			prefix := profileEnvPrefix(id) + "_"
			out[id] = AccountTokens{
				AccountID:     id,
				AppToken:      strings.TrimSpace(getenv(prefix + "APP_TOKEN")),
				UserToken:     strings.TrimSpace(getenv(prefix + "USER_TOKEN")),
				BotToken:      strings.TrimSpace(getenv(prefix + "BOT_TOKEN")),
				SigningSecret: strings.TrimSpace(getenv(prefix + "SIGNING_SECRET")),
			}
		}
		return out
	}

	appTok := strings.TrimSpace(getenv("APP_TOKEN"))
	userTok := strings.TrimSpace(getenv("USER_TOKEN"))
	botTok := strings.TrimSpace(getenv("BOT_TOKEN"))
	sigSecret := strings.TrimSpace(getenv("SIGNING_SECRET"))
	if appTok != "" || userTok != "" || botTok != "" || sigSecret != "" {
		out[DefaultAccountID] = AccountTokens{
			AccountID:     DefaultAccountID,
			AppToken:      appTok,
			UserToken:     userTok,
			BotToken:      botTok,
			SigningSecret: sigSecret,
		}
	}
	return out
}

// SyncEnvAccounts ensures every profile present in tokens exists in SQLite accounts.
func SyncEnvAccounts(store *Store, tokens map[string]AccountTokens) error {
	if store == nil {
		return nil
	}
	for id := range tokens {
		if err := store.EnsureAccount(id); err != nil {
			return err
		}
	}
	return nil
}

// MergeAccountRuntimes merges persisted AccountMeta rows with runtime AccountTokens.
func MergeAccountRuntimes(metas []AccountMeta, tokens map[string]AccountTokens) []AccountRuntime {
	byID := make(map[string]AccountRuntime, len(metas)+len(tokens))
	for _, m := range metas {
		tok := tokens[m.ID]
		tok.AccountID = m.ID
		byID[m.ID] = AccountRuntime{
			AccountMeta: m,
			Tokens:      tok,
		}
	}
	for id, tok := range tokens {
		if _, ok := byID[id]; !ok {
			tok.AccountID = id
			byID[id] = AccountRuntime{
				ID: id, Enabled: true,
				Tokens: tok,
			}
		}
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]AccountRuntime, 0, len(ids))
	for _, id := range ids {
		out = append(out, byID[id])
	}
	return out
}

func cloneTokensMap(m map[string]AccountTokens) map[string]AccountTokens {
	if m == nil {
		return map[string]AccountTokens{}
	}
	return maps.Clone(m)
}
