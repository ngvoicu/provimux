package config

import (
	"os"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/owneronly"
	log "github.com/sirupsen/logrus"
)

// Provimux: the config holds provider keys, client keys and the management key, so it is owner-only (0600).
// ProvimuxOwnerOnlyConfigFile tightens it at start; every save tightens the file it writes (overwriteConfigFile).
// A file someone made readable to a group or to others is set back to 0600, and the log says so.

// ProvimuxOwnerOnlyConfigFile sets the config file at path to 0600 when others could read it, logging that it did.
func ProvimuxOwnerOnlyConfigFile(path string) {
	found, changed, err := owneronly.File(path)
	provimuxLogOwnerOnlyConfig(path, found, changed, err)
}

func provimuxOwnerOnlyConfig(file *os.File) {
	found, changed, err := owneronly.OpenFile(file)
	provimuxLogOwnerOnlyConfig(file.Name(), found, changed, err)
}

func provimuxLogOwnerOnlyConfig(path string, found os.FileMode, changed bool, err error) {
	switch {
	case err != nil && found&0o077 == 0:
		log.Errorf("config file %s: could not check that it is readable by its owner only: %v", path, err)
	case err != nil:
		log.Errorf("config file %s is readable by other users (mode %04o) and could not be made readable by its owner "+
			"only: %v. It holds provider keys, client keys and the management key. Fix it as the file's owner: "+
			"chmod 600 %q (or run Provimux as the file's owner)", path, found, err, path)
	case changed:
		log.Infof("config file %s was readable by other users (mode %04o); it is now readable by its owner only (0600)", path, found)
	}
}
