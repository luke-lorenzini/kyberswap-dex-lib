package boltprop

import (
	"github.com/KyberNetwork/int256"
	v3Utils "github.com/KyberNetwork/uniswapv3-sdk-uint256/utils"
	"github.com/holiman/uint256"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/big256"
)

// swapResult is one priced swap, every amount in raw base units.
type swapResult struct {
	baseOut      uint256.Int
	protocolFee  uint256.Int
	lpFee        uint256.Int
	dynamicFee   uint256.Int
	swapExposure int256.Int // the pair's swap exposure after the swap
}

// baseValueOf is PriceOracle.getSwapPrice's output amount: the base that quoteIn buys before fees.
func (q *QuoteState) baseValueOf(quoteIn *uint256.Int) (baseValue uint256.Int, err error) {
	var overflow bool
	if q.IsAsk {
		_, overflow = baseValue.MulDivOverflow(quoteIn, scale, q.Price)
	} else {
		_, overflow = baseValue.MulDivOverflow(quoteIn, q.Price, scale)
	}
	if overflow {
		return baseValue, ErrOverflow
	}
	return baseValue, nil
}

// minQuoteFor is the smallest quoteIn whose base value is at least baseValue.
func (q *QuoteState) minQuoteFor(baseValue *uint256.Int) (quoteIn uint256.Int, err error) {
	var overflow bool
	if q.IsAsk {
		overflow = mulDivUp(&quoteIn, baseValue, q.Price, scale)
	} else {
		overflow = mulDivUp(&quoteIn, baseValue, scale, q.Price)
	}
	if overflow {
		return quoteIn, ErrOverflow
	}
	return quoteIn, nil
}

// maxQuoteIn is the largest quoteIn whose base value is at most baseReserve.
func (q *QuoteState) maxQuoteIn(baseReserve *uint256.Int) (quoteIn uint256.Int, err error) {
	var next uint256.Int
	if _, overflow := next.AddOverflow(baseReserve, big256.U1); overflow {
		return quoteIn, ErrOverflow
	}
	// The smallest quoteIn that buys baseReserve+1, less one.
	if quoteIn, err = q.minQuoteFor(&next); err != nil {
		return quoteIn, err
	}
	quoteIn.SubUint64(&quoteIn, 1) // minQuoteFor is at least 1: next and the price are not zero
	return quoteIn, nil
}

// mulDivUp sets z to ceil(x*y/d) and reports whether it overflows 256 bits.
func mulDivUp(z, x, y, d *uint256.Int) (overflow bool) {
	return v3Utils.MulDivRoundingUpV2(x, y, d, z) != nil
}

// quote prices a swap of quoteIn as LiquidityPool._quote, SwapFees._fees and
// LiquidityPool._baseOutAfterFees do, with no fee discount.
func (q *QuoteState) quote(fee *FeeConfig, baseReserve, baseDeposited, quoteIn *uint256.Int) (*swapResult, error) {
	if quoteIn.IsZero() {
		return nil, ErrInvalidAmount
	}
	baseValue, err := q.baseValueOf(quoteIn)
	if err != nil {
		return nil, err
	}
	if baseValue.Gt(baseReserve) {
		return nil, ErrInsufficientBase
	}
	if baseValue.IsZero() {
		return nil, ErrInsufficientOutput
	}

	// SwapFees casts the gross move to int128 before it prices any fee.
	move := &baseValue
	if q.IsQuotePool {
		move = quoteIn
	}
	if move.Gt(maxInt128) {
		return nil, ErrOverflow
	}

	var res swapResult
	shortPortion := q.shortPortion(move, &baseValue)
	if err = dynamicFee(&res.dynamicFee, fee, baseReserve, baseDeposited, &baseValue, &shortPortion); err != nil {
		return nil, err
	}
	// A rate is below 2^64 and baseValue below 2^127, so the products fit.
	var rate uint256.Int
	res.protocolFee.Mul(&baseValue, rate.SetUint64(fee.ProtocolRate))
	res.protocolFee.Div(&res.protocolFee, scale)
	res.lpFee.Mul(&baseValue, rate.SetUint64(fee.LpRate))
	res.lpFee.Div(&res.lpFee, scale)

	// _swapExposureDelta: the quote pool's whole quoteIn; the base pool's sale net of the fees
	// that stay in its reserve.
	delta := (*int256.Int)(move).Clone()
	if !q.IsQuotePool {
		var retained uint256.Int
		retained.Add(&res.lpFee, &res.dynamicFee)
		delta.Sub((*int256.Int)(&retained), delta)
	}
	res.swapExposure.Add(q.SwapExposure, delta)
	if !fitsInt128(&res.swapExposure) {
		return nil, ErrOverflow
	}

	var totalFees uint256.Int
	totalFees.Add(&res.protocolFee, &res.lpFee)
	totalFees.Add(&totalFees, &res.dynamicFee)
	if totalFees.Gt(&baseValue) {
		return nil, ErrFeesExceedBaseValue
	}
	if res.baseOut.Sub(&baseValue, &totalFees).IsZero() {
		return nil, ErrInsufficientOutput
	}
	return &res, nil
}

// shortPortion is DynamicFee.shortPortionOf: the end of the trade that takes the pair beyond flat
// against the pool, in base units. move is at most 2^127-1.
func (q *QuoteState) shortPortion(move, baseValue *uint256.Int) (portion uint256.Int) {
	// The pair's short position after the trade: live+move for the quote pool, move-live for the
	// base pool.
	var shortAfter int256.Int
	shortAfter.Add(q.SwapExposure, q.HedgedExposure)
	if !q.IsQuotePool {
		shortAfter.Neg(&shortAfter)
	}
	shortAfter.Add(&shortAfter, (*int256.Int)(move))
	if shortAfter.Sign() <= 0 {
		return portion
	}
	shortPart := (*uint256.Int)(&shortAfter)
	if shortPart.Gt(move) {
		shortPart = move
	}
	// Both factors are below 2^128 and shortPart is at most move, so nothing overflows.
	mulDivUp(&portion, shortPart, baseValue, move)
	return portion
}

// dynamicFee is DynamicFee.amount: the area under the depletion ramp over the deepest
// shortPortion units of the trade's depletion.
func dynamicFee(z *uint256.Int, fee *FeeConfig, baseReserve, baseDeposited, baseValue, shortPortion *uint256.Int) error {
	if z.Clear(); shortPortion.IsZero() {
		return nil
	}
	if fee.MinRate > fee.MaxRate {
		return ErrInvalidFeeConfig
	}
	var rate, rampEnd uint256.Int
	maxRate := uint256.NewInt(fee.MaxRate)
	if _, overflow := rampEnd.MulDivOverflow(rate.SetUint64(fee.RampDepletion), baseDeposited, scale); overflow {
		return ErrOverflow
	}
	if rampEnd.IsZero() {
		// shortPortion is at most baseValue, below 2^127.
		z.Div(z.Mul(shortPortion, maxRate), scale)
		return nil
	}

	var depletionAfter uint256.Int
	if baseDeposited.Gt(baseReserve) {
		depletionAfter.Sub(baseDeposited, baseReserve)
	}
	if _, overflow := depletionAfter.AddOverflow(&depletionAfter, baseValue); overflow {
		return ErrOverflow
	}
	var start, end, onRamp uint256.Int
	start.Sub(&depletionAfter, shortPortion)
	if start.Gt(&rampEnd) {
		start.Set(&rampEnd)
	}
	end.Set(&depletionAfter)
	if end.Gt(&rampEnd) {
		end.Set(&rampEnd)
	}
	onRamp.Sub(&end, &start)

	// onRamp is at most shortPortion, below 2^127, so the products with a rate fit.
	var minRateArea, rampArea, maxRateArea, sum, twoRampEnd uint256.Int
	minRateArea.Div(minRateArea.Mul(&onRamp, rate.SetUint64(fee.MinRate)), scale)

	sum.Add(&start, &end) // each at most rampEnd, itself at most baseDeposited
	if _, overflow := twoRampEnd.AddOverflow(&rampEnd, &rampEnd); overflow {
		return ErrOverflow
	}
	// At most onRamp, since start+end is at most 2*rampEnd.
	rampArea.MulDivOverflow(&onRamp, &sum, &twoRampEnd)
	rampArea.Div(rampArea.Mul(&rampArea, rate.SetUint64(fee.MaxRate-fee.MinRate)), scale)

	maxRateArea.Sub(shortPortion, &onRamp)
	maxRateArea.Div(maxRateArea.Mul(&maxRateArea, maxRate), scale)

	z.Add(&minRateArea, &rampArea)
	z.Add(z, &maxRateArea)
	return nil
}

// fitsInt128 reports whether x is within int128.
func fitsInt128(x *int256.Int) bool {
	var abs int256.Int
	if x.Sign() >= 0 {
		return !(*uint256.Int)(x).Gt(maxInt128)
	}
	abs.Neg(x)
	// -2^127 is the lowest int128.
	return !(*uint256.Int)(abs.Sub(&abs, int256.NewInt(1))).Gt(maxInt128)
}
