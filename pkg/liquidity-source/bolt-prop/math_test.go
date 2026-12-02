package boltprop

import (
	"testing"

	"github.com/KyberNetwork/int256"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

// The dynamic fee examples of the evm-outpost README: 0.1% to 1%, the ramp at 50% of 1,000,000
// deposited, in a base pool.
func TestDynamicFeeExamples(t *testing.T) {
	t.Parallel()
	fee := &FeeConfig{MinRate: 1e15, MaxRate: 1e16, RampDepletion: 5e17}
	deposited := uint256.NewInt(1_000_000)
	for name, tc := range map[string]struct {
		live, reserve, baseValue int64
		want                     uint64
	}{
		"flat, 100,000 from a full pool":                           {0, 1_000_000, 100_000, 190},
		"flat, 100,000 from a depletion of 100,000":                {0, 900_000, 100_000, 370},
		"long 100,000, 200,000 from a full pool":                   {100_000, 1_000_000, 200_000, 370},
		"long 100,000, 100,000 only closes the position":           {100_000, 1_000_000, 100_000, 0},
		"flat, 200,000 from a depletion of 400,000, past the ramp": {0, 600_000, 200_000, 100 + 810 + 1_000},
	} {
		t.Run(name, func(t *testing.T) {
			q := &QuoteState{SwapExposure: int256.NewInt(tc.live), HedgedExposure: int256.NewInt(0)}
			baseValue := uint256.NewInt(uint64(tc.baseValue))
			short := q.shortPortion(baseValue, baseValue)
			var got uint256.Int
			require.NoError(t, dynamicFee(&got, fee, uint256.NewInt(uint64(tc.reserve)), deposited, baseValue, &short))
			require.Equal(t, tc.want, got.Uint64())
		})
	}

	t.Run("no ramp charges the max rate", func(t *testing.T) {
		var got uint256.Int
		flat := &FeeConfig{MinRate: 1e15, MaxRate: 1e16}
		require.NoError(t, dynamicFee(&got, flat, deposited, deposited, uint256.NewInt(100_000), uint256.NewInt(100_000)))
		require.Equal(t, uint64(1_000), got.Uint64())
	})
}

// The quote pool's short part is found in the pair's base and converted at the trade's ratio,
// rounded up.
func TestShortPortionQuotePool(t *testing.T) {
	t.Parallel()
	q := &QuoteState{IsQuotePool: true, SwapExposure: int256.NewInt(-70), HedgedExposure: int256.NewInt(0)}
	// The pair is short 70: of the 100 taken in, 30 land beyond flat, 30/100 of the 1,001 sold.
	got := q.shortPortion(uint256.NewInt(100), uint256.NewInt(1_001))
	require.Equal(t, uint64(301), got.Uint64())
	q.SwapExposure = int256.NewInt(-100)
	got = q.shortPortion(uint256.NewInt(100), uint256.NewInt(1_001))
	require.True(t, got.IsZero())
	q.SwapExposure = int256.NewInt(5)
	got = q.shortPortion(uint256.NewInt(100), uint256.NewInt(1_001))
	require.Equal(t, uint64(1_001), got.Uint64())
}

func TestFitsInt128(t *testing.T) {
	t.Parallel()
	limit := (*int256.Int)(new(uint256.Int).Lsh(uint256.NewInt(1), 127)) // 2^127
	lowest := new(int256.Int).Neg(limit)
	require.False(t, fitsInt128(limit))
	require.True(t, fitsInt128(new(int256.Int).Sub(limit, int256.NewInt(1))))
	require.True(t, fitsInt128(lowest))
	require.False(t, fitsInt128(new(int256.Int).Sub(lowest, int256.NewInt(1))))
}

// maxQuoteIn is the last amount the base reserve covers, and minQuoteFor the first that buys a
// base value, on both oracle sides.
func TestQuoteBounds(t *testing.T) {
	t.Parallel()
	reserve := uint256.NewInt(1_505_926_088_193_321_743)
	for _, q := range []*QuoteState{
		{Price: uint256.NewInt(1_620_377_883), IsAsk: true},
		{Price: uint256.NewInt(1_619_433_658)},
		{Price: uint256.NewInt(3e18), IsAsk: true},
		{Price: uint256.NewInt(3e18)},
	} {
		maxIn, err := q.maxQuoteIn(reserve)
		require.NoError(t, err)
		value, err := q.baseValueOf(&maxIn)
		require.NoError(t, err)
		require.False(t, value.Gt(reserve))
		value, err = q.baseValueOf(new(uint256.Int).AddUint64(&maxIn, 1))
		require.NoError(t, err)
		require.True(t, value.Gt(reserve))

		want := uint256.NewInt(123_456_789_012_345)
		minIn, err := q.minQuoteFor(want)
		require.NoError(t, err)
		value, err = q.baseValueOf(&minIn)
		require.NoError(t, err)
		require.False(t, value.Lt(want))
		value, err = q.baseValueOf(new(uint256.Int).SubUint64(&minIn, 1))
		require.NoError(t, err)
		require.True(t, value.Lt(want))
	}
}
