package boltprop

import (
	"fmt"
	"math/big"
	"slices"
	"time"

	"github.com/goccy/go-json"
	"github.com/holiman/uint256"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/big256"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/bignumber"
)

// PoolSimulator quotes a pool's only trade: an exact amount of a quote token in, the base token
// out. Token 0 is the base token and every other token is a quote token.
type PoolSimulator struct {
	pool.Pool
	Extra
	BaseReserve *uint256.Int
	StaleCheck  bool
}

var _ = pool.RegisterFactory(DexType, NewPoolSimulator)

// NewPoolSimulator reads a record that the tracker refreshed. A record without state, as
// GetNewPools lists it, has an empty Extra and fails here.
func NewPoolSimulator(params pool.FactoryParams) (*PoolSimulator, error) {
	ep := params.EntityPool
	if len(ep.Tokens) < 2 || len(ep.Reserves) != len(ep.Tokens) {
		return nil, fmt.Errorf("%w: %d tokens and %d reserves", ErrInvalidPoolRecord, len(ep.Tokens),
			len(ep.Reserves))
	}
	s := &PoolSimulator{StaleCheck: params.Opts.StaleCheck}
	if err := json.Unmarshal([]byte(ep.Extra), &s.Extra); err != nil {
		return nil, fmt.Errorf("bolt-prop: decode extra: %w", err)
	}
	if s.BaseDeposited == nil || len(s.Quotes) != len(ep.Tokens)-1 {
		return nil, fmt.Errorf("%w: extra has %d quotes for %d tokens", ErrInvalidPoolRecord, len(s.Quotes),
			len(ep.Tokens))
	}
	for _, q := range s.Quotes {
		if q != nil && (q.Price == nil || q.Price.IsZero() || q.SwapExposure == nil || q.HedgedExposure == nil) {
			return nil, fmt.Errorf("%w: quote without price or exposure", ErrInvalidPoolRecord)
		}
	}
	var err error
	if s.BaseReserve, err = uint256.FromDecimal(ep.Reserves[0]); err != nil {
		return nil, fmt.Errorf("%w: base reserve %q", ErrInvalidPoolRecord, ep.Reserves[0])
	}
	tokens := make([]string, len(ep.Tokens))
	reserves := make([]*big.Int, len(ep.Tokens))
	for i, token := range ep.Tokens {
		tokens[i] = token.Address
		reserves[i] = bignumber.NewBig(ep.Reserves[i])
	}
	s.Info = pool.PoolInfo{
		Address:     ep.Address,
		Exchange:    ep.Exchange,
		Type:        ep.Type,
		Tokens:      tokens,
		Reserves:    reserves,
		BlockNumber: ep.BlockNumber,
	}
	return s, nil
}

// CanSwapTo lists the quote tokens for the base token, and nothing for a quote token.
func (s *PoolSimulator) CanSwapTo(token string) []string {
	if s.GetTokenIndex(token) != 0 {
		return nil
	}
	return slices.Clone(s.Info.Tokens[1:])
}

// CanSwapFrom lists the base token for a quote token, and nothing for the base token.
func (s *PoolSimulator) CanSwapFrom(token string) []string {
	if s.GetTokenIndex(token) <= 0 {
		return nil
	}
	return []string{s.Info.Tokens[0]}
}

// quoteState is the state of the swap paying tokenIn for tokenOut, with tokenIn's index.
func (s *PoolSimulator) quoteState(tokenIn, tokenOut string) (*QuoteState, int, error) {
	in, out := s.GetTokenIndex(tokenIn), s.GetTokenIndex(tokenOut)
	if in <= 0 || out != 0 {
		return nil, 0, ErrInvalidToken
	}
	q := s.Quotes[in-1]
	if q == nil {
		return nil, 0, ErrQuoteNotSupported
	}
	// On-chain the price is good until its expiry. The tracked price is older than the one the
	// swap will meet, so it gets PriceGraceMs more.
	if s.StaleCheck && uint64(time.Now().UnixMilli()) > q.ExpiryMs+s.PriceGraceMs {
		return nil, 0, ErrPriceStale
	}
	return q, in, nil
}

func (s *PoolSimulator) CalcAmountOut(params pool.CalcAmountOutParams) (*pool.CalcAmountOutResult, error) {
	q, _, err := s.quoteState(params.TokenAmountIn.Token, params.TokenOut)
	if err != nil {
		return nil, err
	}
	if params.TokenAmountIn.Amount == nil || params.TokenAmountIn.Amount.Sign() <= 0 {
		return nil, ErrInvalidAmount
	}
	quoteIn, overflow := uint256.FromBig(params.TokenAmountIn.Amount)
	if overflow {
		return nil, ErrInvalidAmount
	}
	res, err := q.quote(&s.Fee, s.BaseReserve, s.BaseDeposited, quoteIn)
	if err != nil {
		return nil, err
	}
	return &pool.CalcAmountOutResult{
		TokenAmountOut: &pool.TokenAmount{Token: params.TokenOut, Amount: res.baseOut.ToBig()},
		Fee:            &pool.TokenAmount{Token: params.TokenOut, Amount: res.totalFees().ToBig()},
		Gas:            defaultGas,
		SwapInfo:       res.swapInfo(),
	}, nil
}

// CalcAmountIn finds the smallest quote amount that buys at least the asked base amount. When the
// base reserve cannot cover it, it returns the largest swap and the base amount left over.
func (s *PoolSimulator) CalcAmountIn(params pool.CalcAmountInParams) (*pool.CalcAmountInResult, error) {
	q, _, err := s.quoteState(params.TokenIn, params.TokenAmountOut.Token)
	if err != nil {
		return nil, err
	}
	if params.TokenAmountOut.Amount == nil || params.TokenAmountOut.Amount.Sign() <= 0 {
		return nil, ErrInvalidAmount
	}
	want, overflow := uint256.FromBig(params.TokenAmountOut.Amount)
	if overflow {
		return nil, ErrInvalidAmount
	}
	quote := func(quoteIn *uint256.Int) (swapResult, error) {
		return q.quote(&s.Fee, s.BaseReserve, s.BaseDeposited, quoteIn)
	}

	// The largest swap the base reserve allows.
	hi, err := q.maxQuoteIn(s.BaseReserve)
	if err != nil {
		return nil, err
	}
	best, err := quote(&hi)
	if err != nil {
		return nil, err
	}
	var remaining uint256.Int
	if best.baseOut.Lt(want) {
		remaining.Sub(want, &best.baseOut)
	} else {
		// Before fees the swap must buy at least `want`, so the answer is no lower than lo.
		lo, err := q.minQuoteFor(want)
		if err != nil {
			return nil, err
		}
		// The three fees take at most totalRate of the base value, so a base value of
		// want/(1-totalRate) is enough. It narrows the search when it prices.
		var grossed, rest, guess uint256.Int
		totalRate := s.Fee.LpRate + s.Fee.ProtocolRate + s.Fee.MaxRate
		if totalRate >= s.Fee.LpRate && totalRate < scale.Uint64() &&
			!mulDivUp(&grossed, want, scale, rest.SubUint64(scale, totalRate)) {
			if guess, err = q.minQuoteFor(&grossed); err == nil && guess.Lt(&hi) {
				if res, err := quote(&guess); err == nil && !res.baseOut.Lt(want) {
					hi, best = guess, res
				}
			}
		}
		// hi always buys at least `want`; find the lowest such amount.
		var mid uint256.Int
		for lo.Lt(&hi) {
			mid.Rsh(mid.Add(&lo, &hi), 1)
			if res, err := quote(&mid); err == nil && !res.baseOut.Lt(want) {
				hi.Set(&mid)
				best = res
			} else {
				lo.AddUint64(&mid, 1)
			}
		}
	}

	result := &pool.CalcAmountInResult{
		TokenAmountIn: &pool.TokenAmount{Token: params.TokenIn, Amount: hi.ToBig()},
		Fee:           &pool.TokenAmount{Token: params.TokenAmountOut.Token, Amount: best.totalFees().ToBig()},
		Gas:           defaultGas,
		SwapInfo:      best.swapInfo(),
	}
	if !remaining.IsZero() {
		result.RemainingTokenAmountOut = &pool.TokenAmount{Token: params.TokenAmountOut.Token,
			Amount: remaining.ToBig()}
	}
	return result, nil
}

func (r *swapResult) totalFees() *uint256.Int {
	var total uint256.Int
	total.Add(&r.protocolFee, &r.lpFee)
	return total.Add(&total, &r.dynamicFee)
}

func (r *swapResult) swapInfo() *SwapInfo {
	return &SwapInfo{ProtocolFee: r.protocolFee.Clone(), SwapExposure: r.swapExposure.Clone()}
}

// UpdateBalance books the swap as LiquidityPool._bookSwap and SwapFees.chargeFees do: the quote
// reserve gains the input, the base reserve loses the output and the protocol fee, and the pair's
// swap exposure moves.
func (s *PoolSimulator) UpdateBalance(params pool.UpdateBalanceParams) {
	info, ok := params.SwapInfo.(*SwapInfo)
	in := s.GetTokenIndex(params.TokenAmountIn.Token)
	if !ok || in <= 0 || s.Quotes[in-1] == nil {
		return
	}
	amountOut, overflow := uint256.FromBig(params.TokenAmountOut.Amount)
	if overflow {
		return
	}
	var spent, quoteReserve uint256.Int
	if spent.Add(amountOut, info.ProtocolFee); spent.Gt(s.BaseReserve) {
		return
	}
	amountIn, overflow := uint256.FromBig(params.TokenAmountIn.Amount)
	if overflow || quoteReserve.SetFromBig(s.Info.Reserves[in]) {
		return
	}
	if _, overflow = quoteReserve.AddOverflow(&quoteReserve, amountIn); overflow {
		return
	}
	s.BaseReserve = new(uint256.Int).Sub(s.BaseReserve, &spent)

	q := *s.Quotes[in-1]
	q.SwapExposure = info.SwapExposure.Clone()
	s.Quotes[in-1] = &q

	reserves := slices.Clone(s.Info.Reserves)
	reserves[0] = big256.ToBig(s.BaseReserve)
	reserves[in] = big256.ToBig(&quoteReserve)
	s.Info.Reserves = reserves
}

// CloneState copies the quotes, which UpdateBalance writes by index. UpdateBalance replaces the
// base reserve, a quote's state and the reserves slice whole.
func (s *PoolSimulator) CloneState() pool.IPoolSimulator {
	cloned := *s
	cloned.Quotes = slices.Clone(s.Quotes)
	return &cloned
}

func (s *PoolSimulator) GetMetaInfo(_, _ string) any {
	return PoolMeta{BlockNumber: s.Info.BlockNumber}
}
