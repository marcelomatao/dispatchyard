package config

import (
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
)

// LoadMachineCA reads the CA that issues machines' certificates from the
// PEM files certFile and keyFile, the key readable by its owner only, and
// returns false when both are empty. The error never shows the key.
func LoadMachineCA(certFile, keyFile string) (*machine.CA, bool, error) {
	if certFile == "" && keyFile == "" {
		return nil, false, nil
	}
	cert, err := readSmallFile(certFile)
	if err != nil {
		return nil, false, err
	}
	key, err := readSecretFile("machine_ca_key_file", keyFile)
	if err != nil {
		return nil, false, err
	}
	ca, err := machine.LoadCA(cert, []byte(key))
	if err != nil {
		return nil, false, fmt.Errorf("%w: machine_ca_cert_file and machine_ca_key_file: %w", ErrInvalid, err)
	}
	return ca, true, nil
}
