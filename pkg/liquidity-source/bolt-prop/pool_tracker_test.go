package boltprop

import (
	"bytes"
	"math/big"
	"slices"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/goccy/go-json"
	"github.com/stretchr/testify/require"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/entity"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/testutil"
)

const (
	arbitrumSwapFees = "0x4605a10e574e70f90116c03be468f4ceb1838576"
	arbitrumOracle   = "0xe5af4835c8723a38e5f08833d2a72a5c28f92781"
	arbitrumWethPool = "0x32933380e367ad1f7ec841e33e974ba562c84e8a"
	arbitrumUsdcPool = "0x206954229ce14893d02be919bcd340fb8c2076b2"
)

// chain is the state the stub serves: the Arbitrum deployment at the fixtures' block.
type chain struct {
	feeConfigs []rpcPoolQuote // every pool and quote token with a fee config, all at fee
	configs    map[common.Address]rpcPoolConfig
	quotes     map[common.Address][]common.Address
	reserve    map[common.Address]*big.Int
	deposited  map[common.Address]*big.Int
	fee        rpcPoolFeeConfig
	exposures  []rpcExposure
	prices     []rpcPrice
}

func arbitrumChain() *chain {
	weth, usdc := common.HexToAddress(arbitrumWeth), common.HexToAddress(arbitrumUsdc)
	wethPool, usdcPool := common.HexToAddress(arbitrumWethPool), common.HexToAddress(arbitrumUsdcPool)
	config := func(base common.Address) rpcPoolConfig {
		return rpcPoolConfig{BaseToken: base, OracleAddress: common.HexToAddress(arbitrumOracle),
			SwapFeesAddress: common.HexToAddress(arbitrumSwapFees)}
	}
	c := &chain{
		feeConfigs: []rpcPoolQuote{{wethPool, usdc}, {usdcPool, weth}},
		configs:    map[common.Address]rpcPoolConfig{wethPool: config(weth), usdcPool: config(usdc)},
		quotes:     map[common.Address][]common.Address{wethPool: {usdc}, usdcPool: {weth}},
		reserve:    map[common.Address]*big.Int{wethPool: big.NewInt(1505926088193321743), usdcPool: big.NewInt(2492661296)},
		deposited:  map[common.Address]*big.Int{wethPool: big.NewInt(1505926088193321743), usdcPool: big.NewInt(2492661296)},
		exposures:  make([]rpcExposure, 1),
		prices:     make([]rpcPrice, 1),
	}
	c.fee.ProtocolRate = 5e13
	c.fee.DynamicFee.MaxRate, c.fee.DynamicFee.RampDepletion = 8e14, 1e18
	c.exposures[0].Base, c.exposures[0].Quote = weth, usdc
	c.exposures[0].Entry.SwapExposure, c.exposures[0].Entry.HedgedExposure = big.NewInt(5926088193321743), big.NewInt(0)
	c.prices[0].Pair.Base, c.prices[0].Pair.Quote = rpcAsset{weth, 18}, rpcAsset{usdc, 6}
	c.prices[0].Bid, c.prices[0].Ask, c.prices[0].ExpiryTimeMs = big.NewInt(1619433658), big.NewInt(1620377883), 1796069980186
	return c
}

func (c *chain) respond(t testing.TB) func(common.Address, []byte) (bool, []byte) {
	pack := func(contract abi.ABI, method string, values ...any) (bool, []byte) {
		ret, err := contract.Methods[method].Outputs.Pack(values...)
		if err != nil {
			t.Errorf("pack %s: %v", method, err)
			return false, nil
		}
		return true, ret
	}
	is := func(contract abi.ABI, method string, data []byte) bool {
		return bytes.HasPrefix(data, contract.Methods[method].ID)
	}
	return func(to common.Address, data []byte) (bool, []byte) {
		switch {
		case is(swapFeesABI, swapFeesMethodGetAllPoolFeeConfigs, data):
			return pack(swapFeesABI, swapFeesMethodGetAllPoolFeeConfigs, c.feeConfigs)
		case is(swapFeesABI, swapFeesMethodGetPoolFeeConfig, data):
			// As on-chain, the call reverts for a pool and quote token without a fee config.
			key := rpcPoolQuote{common.BytesToAddress(data[4:36]), common.BytesToAddress(data[36:68])}
			if !slices.Contains(c.feeConfigs, key) {
				return false, nil
			}
			return pack(swapFeesABI, swapFeesMethodGetPoolFeeConfig, c.fee)
		case is(swapFeesABI, swapFeesMethodGetAllExposures, data):
			return pack(swapFeesABI, swapFeesMethodGetAllExposures, c.exposures)
		case is(oracleABI, oracleMethodGetAllPrices, data):
			return pack(oracleABI, oracleMethodGetAllPrices, c.prices)
		case is(poolABI, poolMethodGetConfig, data):
			return pack(poolABI, poolMethodGetConfig, c.configs[to])
		case is(poolABI, poolMethodGetQuoteTokens, data):
			return pack(poolABI, poolMethodGetQuoteTokens, c.quotes[to])
		case is(poolABI, poolMethodGetBaseReserve, data):
			return pack(poolABI, poolMethodGetBaseReserve, c.reserve[to])
		case is(poolABI, poolMethodGetBaseDeposited, data):
			return pack(poolABI, poolMethodGetBaseDeposited, c.deposited[to])
		case is(poolABI, poolMethodGetQuoteReserve, data):
			// As on-chain, the call reverts for a token that is not listed and has no reserve.
			if !slices.Contains(c.quotes[to], common.BytesToAddress(data[4:36])) {
				return false, nil
			}
			return pack(poolABI, poolMethodGetQuoteReserve, big.NewInt(0))
		}
		t.Errorf("unexpected call to %s: %x", to, data)
		return false, nil
	}
}

func track(t *testing.T, c *chain, p entity.Pool) (entity.Pool, Extra) {
	t.Helper()
	stub := testutil.NewMulticallStub(t, c.respond(t)).At(26530441, 1796069977)
	tracker, err := NewPoolTracker(&Config{DexID: DexType, SwapFeesAddress: arbitrumSwapFees}, stub.Client())
	require.NoError(t, err)
	got, err := tracker.GetNewPoolState(t.Context(), p, pool.GetNewPoolStateParams{})
	require.NoError(t, err)
	var extra Extra
	require.NoError(t, json.Unmarshal([]byte(got.Extra), &extra))
	return got, extra
}

// The tracker reads the chain the fixtures were taken from into the fixtures' records.
func TestPoolTracker(t *testing.T) {
	for _, name := range []string{"weth_pool", "usdc_pool"} {
		want := fixture(t, name)
		listed := want
		listed.Extra, listed.Reserves, listed.BlockNumber = "", entity.PoolReserves{"0", "0"}, 0
		got, _ := track(t, arbitrumChain(), listed)
		require.JSONEq(t, want.Extra, got.Extra, name)
		require.Equal(t, want.Reserves, got.Reserves, name)
		require.Equal(t, want.StaticExtra, got.StaticExtra, name)
		require.Equal(t, uint64(26530441), got.BlockNumber, name)
	}
}

// Whatever makes the on-chain swap revert leaves the quote token without state and, with no quote
// token left, the base reserve at zero.
func TestPoolTrackerUnswappable(t *testing.T) {
	wethPool := common.HexToAddress(arbitrumWethPool)
	for name, change := range map[string]func(c *chain){
		"the quote has no fee config":    func(c *chain) { c.feeConfigs = c.feeConfigs[1:] },
		"the quote token was removed":    func(c *chain) { c.quotes[wethPool] = nil },
		"the pair has no exposure entry": func(c *chain) { c.exposures = nil },
		"the pair has no price":          func(c *chain) { c.prices = nil },
		"the pair was never posted":      func(c *chain) { c.prices[0].Bid, c.prices[0].Ask = big.NewInt(0), big.NewInt(0) },
	} {
		t.Run(name, func(t *testing.T) {
			c := arbitrumChain()
			change(c)
			got, extra := track(t, c, fixture(t, "weth_pool"))
			require.Equal(t, []*QuoteState{nil}, extra.Quotes)
			require.Equal(t, entity.PoolReserves{"0", "0"}, got.Reserves)
			_, err := NewPoolSimulator(pool.FactoryParams{EntityPool: got})
			require.NoError(t, err)
		})
	}
}

// A pool pointed at another oracle gets the new address and no quotes, since the prices read
// were the old oracle's. The next refresh reads the new one.
func TestPoolTrackerOracleChanged(t *testing.T) {
	c := arbitrumChain()
	wethPool := common.HexToAddress(arbitrumWethPool)
	config := c.configs[wethPool]
	config.OracleAddress = common.HexToAddress("0x00000000000000000000000000000000000000aa")
	c.configs[wethPool] = config

	got, extra := track(t, c, fixture(t, "weth_pool"))
	require.Equal(t, []*QuoteState{nil}, extra.Quotes)
	require.JSONEq(t, `{"oracle":"0x00000000000000000000000000000000000000aa","swapFees":"`+arbitrumSwapFees+`"}`,
		got.StaticExtra)

	_, extra = track(t, c, got)
	require.NotNil(t, extra.Quotes[0])
}

// A quote token listed after the record was made joins it on the first refresh, without state.
// The second refresh reads its state.
func TestPoolTrackerQuoteTokenAdded(t *testing.T) {
	c := arbitrumChain()
	wethPool := common.HexToAddress(arbitrumWethPool)
	added := common.HexToAddress("0x00000000000000000000000000000000000000bb")
	c.quotes[wethPool] = append(c.quotes[wethPool], added)
	c.prices = append(c.prices, c.prices[0])
	c.prices[1].Pair.Quote = rpcAsset{added, 6}
	c.exposures = append(c.exposures, c.exposures[0])
	c.exposures[1].Quote = added
	c.feeConfigs = append(c.feeConfigs, rpcPoolQuote{wethPool, added})

	p := fixture(t, "weth_pool")
	got, extra := track(t, c, p)
	require.Len(t, p.Tokens, 2, "the record passed in is not changed")
	require.Len(t, got.Tokens, 3)
	require.Equal(t, &entity.PoolToken{Address: "0x00000000000000000000000000000000000000bb", Swappable: true},
		got.Tokens[2])
	require.Equal(t, entity.PoolReserves{"1505926088193321743", "0", "0"}, got.Reserves)
	require.NotNil(t, extra.Quotes[0])
	require.Nil(t, extra.Quotes[1])
	_, err := NewPoolSimulator(pool.FactoryParams{EntityPool: got})
	require.NoError(t, err)

	got, extra = track(t, c, got)
	require.Len(t, got.Tokens, 3)
	require.NotNil(t, extra.Quotes[1])
}

// The exposure entry is found in either orientation, and the oracle pair too: the USDC pool is
// the quote pool of WETH/USDC and sells at its bid.
func TestPoolTrackerOrientation(t *testing.T) {
	_, extra := track(t, arbitrumChain(), fixture(t, "usdc_pool"))
	require.True(t, extra.Quotes[0].IsQuotePool)
	require.False(t, extra.Quotes[0].IsAsk)
	require.Equal(t, "1619433658", extra.Quotes[0].Price.Dec())

	_, extra = track(t, arbitrumChain(), fixture(t, "weth_pool"))
	require.False(t, extra.Quotes[0].IsQuotePool)
	require.True(t, extra.Quotes[0].IsAsk)
	require.Equal(t, "1620377883", extra.Quotes[0].Price.Dec())
}

func TestPoolTrackerInvalidRecord(t *testing.T) {
	stub := testutil.NewMulticallStub(t, arbitrumChain().respond(t))
	tracker, err := NewPoolTracker(&Config{DexID: DexType}, stub.Client())
	require.NoError(t, err)
	p := fixture(t, "weth_pool")
	for name, change := range map[string]func(p *entity.Pool){
		"one token":             func(p *entity.Pool) { p.Tokens = p.Tokens[:1] },
		"no static extra":       func(p *entity.Pool) { p.StaticExtra = "{}" },
		"another base token":    func(p *entity.Pool) { p.Tokens = []*entity.PoolToken{p.Tokens[1], p.Tokens[0]} },
		"malformed static data": func(p *entity.Pool) { p.StaticExtra = `{"oracle":"0x12","swapFees":"0x34"}` },
	} {
		t.Run(name, func(t *testing.T) {
			bad := p
			change(&bad)
			_, err := tracker.GetNewPoolState(t.Context(), bad, pool.GetNewPoolStateParams{})
			require.ErrorIs(t, err, ErrInvalidPoolRecord)
		})
	}
}
