package httpapi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// The built-in account resolver resolves nothing, and says so.
func TestTheBuiltInAccountResolverRefuses(t *testing.T) {
	uid, err := unresolvedAccounts{}.EffectiveUser(context.Background(), &TargetConn{Target: "node:n1", Host: "box", User: "dev"})
	require.Empty(t, uid)
	require.EqualError(t, err, "cannot resolve the account on box yet")
}
