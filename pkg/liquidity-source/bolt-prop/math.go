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
func (q *QuoteState) quote(fee *FeeConfig, baseReserve, baseDeposited, quoteIn *uint256.Int) (res swapResult, err error) {
	if quoteIn.IsZero() {
		return res, ErrInvalidAmount
	}
	baseValue, err := q.baseValueOf(quoteIn)
	if err != nil {
		return res, err
	}
	if baseValue.Gt(baseReserve) {
		return res, ErrInsufficientBase
	}
	if baseValue.IsZero() {
		return res, ErrInsufficientOutput
	}

	// SwapFees casts the gross move to int128 before it prices any fee.
	move := &baseValue
	if q.IsQuotePool {
		move = quoteIn
	}
	if move.Gt(maxInt128) {
		return res, ErrOverflow
	}

	shortPortion := q.shortPortion(move, &baseValue)
	if err = dynamicFee(&res.dynamicFee, fee, baseReserve, baseDeposited, &baseValue, &shortPortion); err != nil {
		return res, err
	}
	// A quote pool's baseValue is bound only by the base reserve, so the products can pass 256 bits.
	var rate uint256.Int
	if _, overflow := res.protocolFee.MulDivOverflow(&baseValue, rate.SetUint64(fee.ProtocolRate), scale); overflow {
		return res, ErrOverflow
	}
	if _, overflow := res.lpFee.MulDivOverflow(&baseValue, rate.SetUint64(fee.LpRate), scale); overflow {
		return res, ErrOverflow
	}

	// _swapExposureDelta: the quote pool's whole quoteIn; the base pool's sale net of the fees
	// that stay in its reserve.
	var delta int256.Int
	delta.Set((*int256.Int)(move))
	if !q.IsQuotePool {
		var retained uint256.Int
		retained.Add(&res.lpFee, &res.dynamicFee)
		delta.Sub((*int256.Int)(&retained), &delta)
	}
	res.swapExposure.Add(q.SwapExposure, &delta)
	if !fitsInt128(&res.swapExposure) {
		return res, ErrOverflow
	}

	var totalFees uint256.Int
	totalFees.Add(&res.protocolFee, &res.lpFee)
	totalFees.Add(&totalFees, &res.dynamicFee)
	if totalFees.Gt(&baseValue) {
		return res, ErrFeesExceedBaseValue
	}
	if res.baseOut.Sub(&baseValue, &totalFees).IsZero() {
		return res, ErrInsufficientOutput
	}
	return res, nil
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
	// shortPart is at most move, so the result is at most baseValue and cannot overflow.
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
	var rate, rampEnd, maxRateInt uint256.Int
	maxRate := maxRateInt.SetUint64(fee.MaxRate)
	if _, overflow := rampEnd.MulDivOverflow(rate.SetUint64(fee.RampDepletion), baseDeposited, scale); overflow {
		return ErrOverflow
	}
	if rampEnd.IsZero() {
		if _, overflow := z.MulDivOverflow(shortPortion, maxRate, scale); overflow {
			return ErrOverflow
		}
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

	// onRamp is at most shortPortion, which a quote pool bounds only by the base reserve, so the
	// products with a rate can pass 256 bits.
	var minRateArea, rampArea, maxRateArea, sum, twoRampEnd uint256.Int
	if _, overflow := minRateArea.MulDivOverflow(&onRamp, rate.SetUint64(fee.MinRate), scale); overflow {
		return ErrOverflow
	}

	sum.Add(&start, &end) // each at most rampEnd, itself at most baseDeposited
	if _, overflow := twoRampEnd.AddOverflow(&rampEnd, &rampEnd); overflow {
		return ErrOverflow
	}
	// At most onRamp, since start+end is at most 2*rampEnd.
	rampArea.MulDivOverflow(&onRamp, &sum, &twoRampEnd)
	if _, overflow := rampArea.MulDivOverflow(&rampArea, rate.SetUint64(fee.MaxRate-fee.MinRate), scale); overflow {
		return ErrOverflow
	}

	maxRateArea.Sub(shortPortion, &onRamp)
	if _, overflow := maxRateArea.MulDivOverflow(&maxRateArea, maxRate, scale); overflow {
		return ErrOverflow
	}

	// Each area is at most its part of shortPortion times a rate below 2^64 over 1e18; the sum is
	// checked as the chain's checked add is.
	if _, overflow := z.AddOverflow(&minRateArea, &rampArea); overflow {
		return ErrOverflow
	}
	if _, overflow := z.AddOverflow(z, &maxRateArea); overflow {
		return ErrOverflow
	}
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
