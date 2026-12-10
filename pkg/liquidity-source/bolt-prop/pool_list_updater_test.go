package boltprop

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/entity"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/testutil"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/valueobject"
)

func TestNewPoolsListUpdater_InvalidSwapFeesAddress(t *testing.T) {
	for _, address := range []string{"", "0x1234", valueobject.ZeroAddress} {
		_, err := NewPoolsListUpdater(&Config{DexID: DexType, SwapFeesAddress: address}, nil)
		require.ErrorIs(t, err, ErrInvalidSwapFeesAddress, "swap fees %q", address)
	}
}

func TestPoolsListUpdater(t *testing.T) {
	c := arbitrumChain()
	// A pool with a fee config for two quote tokens is listed once.
	c.feeConfigs = append(c.feeConfigs, rpcPoolQuote{common.HexToAddress(arbitrumWethPool),
		common.HexToAddress("0x00000000000000000000000000000000000000cc")})
	stub := testutil.NewMulticallStub(t, c.respond(t))
	u, err := NewPoolsListUpdater(&Config{DexID: DexType, SwapFeesAddress: arbitrumSwapFees}, stub.Client())
	require.NoError(t, err)

	pools, cursor, err := u.GetNewPools(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, pools, 2)
	for i, name := range []string{"weth_pool", "usdc_pool"} {
		want := fixture(t, name)
		require.Equal(t, want.Address, pools[i].Address)
		require.Equal(t, DexType, pools[i].Type)
		require.Equal(t, entity.PoolReserves{"0", "0"}, pools[i].Reserves)
		require.Equal(t, want.StaticExtra, pools[i].StaticExtra)
		require.Len(t, pools[i].Tokens, 2)
		for j, token := range pools[i].Tokens {
			require.Equal(t, entity.PoolToken{Address: want.Tokens[j].Address, Swappable: true}, *token)
		}
	}

	again, cursor, err := u.GetNewPools(t.Context(), cursor)
	require.NoError(t, err)
	require.Empty(t, again)

	// A pool with no quote token is listed once it has one.
	added := common.HexToAddress("0x00000000000000000000000000000000000000bb")
	c.feeConfigs = append(c.feeConfigs, rpcPoolQuote{added, common.HexToAddress(arbitrumUsdc)})
	c.configs[added] = c.configs[common.HexToAddress(arbitrumWethPool)]
	again, cursor, err = u.GetNewPools(t.Context(), cursor)
	require.NoError(t, err)
	require.Empty(t, again)
	c.quotes[added] = []common.Address{common.HexToAddress(arbitrumUsdc)}
	again, _, err = u.GetNewPools(t.Context(), cursor)
	require.NoError(t, err)
	require.Len(t, again, 1)
	require.Equal(t, "0x00000000000000000000000000000000000000bb", again[0].Address)
}
