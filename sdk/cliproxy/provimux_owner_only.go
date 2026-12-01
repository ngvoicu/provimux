package cliproxy

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/owneronly"
	log "github.com/sirupsen/logrus"
)

// provimuxOwnerOnlyAuthDir sets the files Provimux writes in the auth folder (login credentials, kv.db and its
// affinity files, provimux-answered.v1) to 0600 at start when others could read them, and logs it. Other files
// there, and the folder itself, keep their modes (a new folder is created 0700 by ensureAuthDir).
func provimuxOwnerOnlyAuthDir(authDir string) {
	changed, err := owneronly.AuthFiles(authDir)
	if changed > 0 {
		log.Infof("auth directory %s: %d file(s) Provimux writes (logins, its state) were readable by other users; "+
			"they are now readable by their owner only (0600)", authDir, changed)
	}
	if err != nil {
		log.Errorf("auth directory %s: could not make the login and state files readable by their owner only: %v; "+
			"their owner must run chmod 600 on them", authDir, err)
	}
}
