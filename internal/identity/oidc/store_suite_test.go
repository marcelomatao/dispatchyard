package oidc_test

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc/storetest"
)

func TestMemoryStoreConformance(t *testing.T) {
	storetest.Run(t, func(_ *testing.T, now func() time.Time) oidc.Store {
		return oidc.NewMemoryStore(now)
	})
}
