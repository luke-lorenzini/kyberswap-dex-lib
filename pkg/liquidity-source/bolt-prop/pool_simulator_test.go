package boltprop

import (
	"bytes"
	"math/big"
	"os"
	"testing"
	"time"

	"github.com/KyberNetwork/msgpack/v5"
	"github.com/goccy/go-json"
	"github.com/stretchr/testify/require"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/entity"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/testutil"
)

const (
	arbitrumWeth = "0x82af49447d8a07e3bd95bd0d56f35241523fbab1"
	arbitrumUsdc = "0xaf88d065e77c8cc2239327c5edb3a432268e5831"
)

// The fixtures are the two Arbitrum pools as the tracker read them at one block: the WETH pool
// sells WETH at the ask of WETH/USDC, the USDC pool sells USDC at its bid. They share the pair's
// exposure entry, long 0.0059 WETH.
func fixture(tb testing.TB, name string) entity.Pool {
	tb.Helper()
	data, err := os.ReadFile("testdata/" + name + ".json")
	require.NoError(tb, err)
	var p entity.Pool
	require.NoError(tb, json.Unmarshal(data, &p))
	return p
}

func newSim(tb testing.TB, p entity.Pool, staleCheck bool) *PoolSimulator {
	tb.Helper()
	sim, err := NewPoolSimulator(pool.FactoryParams{EntityPool: p, Opts: pool.FactoryOpts{StaleCheck: staleCheck}})
	require.NoError(tb, err)
	return sim
}

// The expected outputs are what the pools' simulateSwap returned on the fixtures' state.
func TestCalcAmountOut(t *testing.T) {
	t.Parallel()
	testutil.TestCalcAmountOut(t, newSim(t, fixture(t, "weth_pool"), false), map[int]map[int]map[string]string{
		1: {0: {
			"1":          "617109139",
			"244017":     "150585120736309",
			"2440170":    "1505851207363091",
			"24401694":   "15058457462015235", // the first size to pay a dynamic fee
			"244016933":  "150579065013714270",
			"1220084664": "752774813051986620",
			"2196152394": "1354777801934185539",
			"2440169327": "", // one more than the base reserve covers
		}},
		0: {1: {"1000000000000000": ""}}, // the pool does not buy its base
	})
	testutil.TestCalcAmountOut(t, newSim(t, fixture(t, "usdc_pool"), false), map[int]map[int]map[string]string{
		1: {0: {
			"1":                   "", // buys less than one unit
			"153921791404437":     "249254",
			"1539217914044368":    "2492537",
			"15392179140443678":   "24925267",
			"153921791404436773":  "249243696",
			"769608957022183863":  "1246019066",
			"1385296122639930953": "2242475376",
			"1539217914044367726": "",
		}},
		0: {1: {"1000000": ""}},
	})
}

func TestCalcAmountIn(t *testing.T) {
	t.Parallel()
	testutil.TestCalcAmountIn(t, newSim(t, fixture(t, "weth_pool"), false))
	testutil.TestCalcAmountIn(t, newSim(t, fixture(t, "usdc_pool"), false))
}

// CalcAmountIn returns the smallest input, and the largest swap with the rest when the reserve
// cannot cover the output.
func TestCalcAmountInBounds(t *testing.T) {
	t.Parallel()
	sim := newSim(t, fixture(t, "weth_pool"), false)
	out := func(amountIn *big.Int) *big.Int {
		res, err := sim.CalcAmountOut(pool.CalcAmountOutParams{
			TokenAmountIn: pool.TokenAmount{Token: arbitrumUsdc, Amount: amountIn}, TokenOut: arbitrumWeth})
		require.NoError(t, err)
		return res.TokenAmountOut.Amount
	}
	for _, want := range []string{"617109139", "15058457462015235", "752774813051986620", "1354777801934185539"} {
		wantOut, _ := new(big.Int).SetString(want, 10)
		res, err := sim.CalcAmountIn(pool.CalcAmountInParams{
			TokenAmountOut: pool.TokenAmount{Token: arbitrumWeth, Amount: wantOut}, TokenIn: arbitrumUsdc})
		require.NoError(t, err)
		require.Nil(t, res.RemainingTokenAmountOut)
		in := res.TokenAmountIn.Amount
		require.True(t, out(in).Cmp(wantOut) >= 0, "%s buys %s, want %s", in, out(in), wantOut)
		if in.Cmp(big.NewInt(1)) > 0 {
			require.Negative(t, out(new(big.Int).Sub(in, big.NewInt(1))).Cmp(wantOut), "%s is not the smallest", in)
		}
	}

	// More than the whole reserve: the largest swap, 2440169326, and what it leaves.
	wantOut, _ := new(big.Int).SetString("2000000000000000000", 10)
	res, err := sim.CalcAmountIn(pool.CalcAmountInParams{
		TokenAmountOut: pool.TokenAmount{Token: arbitrumWeth, Amount: wantOut}, TokenIn: arbitrumUsdc})
	require.NoError(t, err)
	require.Equal(t, "2440169326", res.TokenAmountIn.Amount.String())
	filled := new(big.Int).Sub(wantOut, res.RemainingTokenAmountOut.Amount)
	require.Equal(t, out(res.TokenAmountIn.Amount).String(), filled.String())

	_, err = sim.CalcAmountIn(pool.CalcAmountInParams{
		TokenAmountOut: pool.TokenAmount{Token: arbitrumUsdc, Amount: big.NewInt(1e6)}, TokenIn: arbitrumWeth})
	require.ErrorIs(t, err, ErrInvalidToken)
}

func TestCanSwap(t *testing.T) {
	t.Parallel()
	sim := newSim(t, fixture(t, "weth_pool"), false)
	require.Equal(t, []string{arbitrumWeth}, sim.CanSwapFrom(arbitrumUsdc))
	require.Empty(t, sim.CanSwapFrom(arbitrumWeth))
	require.Equal(t, []string{arbitrumUsdc}, sim.CanSwapTo(arbitrumWeth))
	require.Empty(t, sim.CanSwapTo(arbitrumUsdc))
	require.Equal(t, PoolMeta{BlockNumber: 26530441}, sim.GetMetaInfo(arbitrumUsdc, arbitrumWeth))
}

// Route finding (StaleCheck) rejects a price past its expiry and grace; indexing never does.
func TestStaleCheck(t *testing.T) {
	t.Parallel()
	params := pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: arbitrumUsdc, Amount: big.NewInt(1e6)}, TokenOut: arbitrumWeth}
	p := fixture(t, "weth_pool")
	_, err := newSim(t, p, false).CalcAmountOut(params)
	require.NoError(t, err)
	_, err = newSim(t, p, true).CalcAmountOut(params)
	require.ErrorIs(t, err, ErrPriceStale)
	_, err = newSim(t, p, true).CalcAmountIn(pool.CalcAmountInParams{
		TokenAmountOut: pool.TokenAmount{Token: arbitrumWeth, Amount: big.NewInt(1e15)}, TokenIn: arbitrumUsdc})
	require.ErrorIs(t, err, ErrPriceStale)

	withExpiry := func(expiry time.Time) entity.Pool {
		var extra Extra
		require.NoError(t, json.Unmarshal([]byte(p.Extra), &extra))
		extra.Quotes[0].ExpiryMs = uint64(expiry.UnixMilli())
		data, err := json.Marshal(&extra)
		require.NoError(t, err)
		aged := p
		aged.Extra = string(data)
		return aged
	}
	// Expired 10 seconds ago, within the 30-second grace.
	_, err = newSim(t, withExpiry(time.Now().Add(-10*time.Second)), true).CalcAmountOut(params)
	require.NoError(t, err)
	_, err = newSim(t, withExpiry(time.Now().Add(-time.Minute)), true).CalcAmountOut(params)
	require.ErrorIs(t, err, ErrPriceStale)
}

// A quote token the tracker found no price or exposure for cannot be swapped.
func TestQuoteNotSupported(t *testing.T) {
	t.Parallel()
	p := fixture(t, "weth_pool")
	var extra Extra
	require.NoError(t, json.Unmarshal([]byte(p.Extra), &extra))
	extra.Quotes[0] = nil
	data, err := json.Marshal(&extra)
	require.NoError(t, err)
	p.Extra = string(data)
	_, err = newSim(t, p, false).CalcAmountOut(pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: arbitrumUsdc, Amount: big.NewInt(1e6)}, TokenOut: arbitrumWeth})
	require.ErrorIs(t, err, ErrQuoteNotSupported)
}

// UpdateBalance books a swap as the pool does: the base reserve loses the output and the protocol
// fee, the quote reserve gains the input, and the base pool's swap exposure falls by the base
// value less the retained fees.
func TestUpdateBalance(t *testing.T) {
	t.Parallel()
	sim := newSim(t, fixture(t, "weth_pool"), false)
	params := pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: arbitrumUsdc, Amount: big.NewInt(244016933)}, TokenOut: arbitrumWeth}
	first, err := sim.CalcAmountOut(params)
	require.NoError(t, err)
	again, err := sim.CalcAmountOut(params)
	require.NoError(t, err)
	require.Equal(t, first.TokenAmountOut.Amount, again.TokenAmountOut.Amount)

	info := first.SwapInfo.(*SwapInfo)
	// baseValue = 244016933e18/1620377883, the protocol fee 0.005% of it, the dynamic fee 6014376282563.
	require.Equal(t, "7529630451022", info.ProtocolFee.Dec())
	require.Equal(t, "150579065013714270", first.TokenAmountOut.Amount.String())
	sim.UpdateBalance(pool.UpdateBalanceParams{TokenAmountIn: params.TokenAmountIn,
		TokenAmountOut: *first.TokenAmountOut, Fee: *first.Fee, SwapInfo: first.SwapInfo})

	require.Equal(t, "1355339493549156451", sim.Info.Reserves[0].String()) // less the output and the protocol fee
	require.Equal(t, "1355339493549156451", sim.BaseReserve.Dec())
	require.Equal(t, "244016933", sim.Info.Reserves[1].String())
	// 5926088193321743 less the base value net of the dynamic fee, which stays in the reserve.
	require.Equal(t, "-144660506450843549", sim.Quotes[0].SwapExposure.Dec())

	// The pair is now short, so the same swap pays a dynamic fee on all of it, from a deeper pool.
	second, err := sim.CalcAmountOut(params)
	require.NoError(t, err)
	require.Negative(t, second.TokenAmountOut.Amount.Cmp(first.TokenAmountOut.Amount))
}

func TestCloneState(t *testing.T) {
	t.Parallel()
	swap := pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: arbitrumUsdc, Amount: big.NewInt(244016933)}, TokenOut: arbitrumWeth}
	sim := newSim(t, fixture(t, "weth_pool"), false)
	testutil.TestCloneIsolation(t, sim, map[string]testutil.CloneOp{
		"one swap":  testutil.SwapOp(swap),
		"two swaps": testutil.SwapOp(swap, swap),
	})
	require.Equal(t, "5926088193321743", sim.Quotes[0].SwapExposure.Dec())
	require.Equal(t, "1505926088193321743", sim.BaseReserve.Dec())
}

// A simulator after an update round-trips through msgpack with Kyber's encoder options and quotes
// the same.
func TestMsgpack(t *testing.T) {
	t.Parallel()
	params := pool.CalcAmountOutParams{
		TokenAmountIn: pool.TokenAmount{Token: arbitrumUsdc, Amount: big.NewInt(244016933)}, TokenOut: arbitrumWeth}
	sim := newSim(t, fixture(t, "weth_pool"), true)
	sim.StaleCheck = false
	testutil.SwapOp(params)(t, sim)
	sim.StaleCheck = true

	var buffer bytes.Buffer
	encoder := msgpack.NewEncoder(&buffer)
	encoder.IncludeUnexported(true)
	encoder.SetForceAsArray(true)
	require.NoError(t, encoder.Encode(sim))
	var decoded PoolSimulator
	decoder := msgpack.NewDecoder(&buffer)
	decoder.IncludeUnexported(true)
	decoder.SetForceAsArray(true)
	require.NoError(t, decoder.Decode(&decoded))

	require.Equal(t, sim.Extra, decoded.Extra)
	require.Equal(t, sim.BaseReserve, decoded.BaseReserve)
	require.True(t, decoded.StaleCheck)
	sim.StaleCheck, decoded.StaleCheck = false, false
	want, err := sim.CalcAmountOut(params)
	require.NoError(t, err)
	got, err := decoded.CalcAmountOut(params)
	require.NoError(t, err)
	require.Equal(t, want.TokenAmountOut.Amount, got.TokenAmountOut.Amount)
}
