package cliproxy

import (
	"errors"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/owneronly"
	log "github.com/sirupsen/logrus"
)

// provimuxOwnerOnlyAuthDir keeps the auth directory (logins, tokens, Provimux's state) owner-only at start: the
// directory 0700, and its files 0600 and subdirectories 0700, when others could read them. A new one is created
// 0700 (ensureAuthDir). It logs what it changed; it never stops the start.
func provimuxOwnerOnlyAuthDir(authDir string) {
	result, err := owneronly.Dir(authDir)
	if errors.Is(err, owneronly.ErrNotOwnDir) {
		log.Warnf("auth directory %s is the root or the home directory, or above it: its permissions are left as "+
			"they are; set auth-dir to a directory of its own", authDir)
		return
	}
	if result.Changed() {
		msg := "auth directory %s: made readable by its owner only (%d file(s) set to 0600, %d folder(s) to 0700"
		args := []any{authDir, result.Files, result.Subdirs}
		if result.Dir {
			msg += ", the directory itself from %04o to 0700"
			args = append(args, result.DirFound)
		}
		log.Infof(msg+")", args...)
	}
	if err != nil {
		log.Warnf("auth directory %s: could not make every entry owner-only: %v; run: chmod 700 %q && chmod 600 %q/*.json",
			authDir, err, authDir, authDir)
	}
}
