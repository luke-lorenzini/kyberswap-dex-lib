package boltprop

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"time"

	"github.com/KyberNetwork/ethrpc"
	"github.com/KyberNetwork/int256"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/goccy/go-json"
	"github.com/holiman/uint256"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/entity"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool"
	pooltrack "github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool/tracker"
)

type PoolTracker struct {
	cfg          *Config
	ethrpcClient *ethrpc.Client
}

var _ = pooltrack.RegisterFactoryCE(DexType, NewPoolTracker)

func NewPoolTracker(cfg *Config, ethrpcClient *ethrpc.Client) (*PoolTracker, error) {
	return &PoolTracker{cfg: cfg, ethrpcClient: ethrpcClient}, nil
}

// GetNewPoolState reads the pool, its fee configs, the exposures and the prices in one multicall,
// so they are all of one block.
func (t *PoolTracker) GetNewPoolState(
	ctx context.Context,
	p entity.Pool,
	_ pool.GetNewPoolStateParams,
) (entity.Pool, error) {
	if len(p.Tokens) < 2 {
		return p, fmt.Errorf("%w: %d tokens", ErrInvalidPoolRecord, len(p.Tokens))
	}
	var staticExtra StaticExtra
	if err := json.Unmarshal([]byte(p.StaticExtra), &staticExtra); err != nil {
		return p, fmt.Errorf("bolt-prop: decode static extra: %w", err)
	}
	oracle, ok := parseNonzeroAddress(staticExtra.Oracle)
	swapFees, ok2 := parseNonzeroAddress(staticExtra.SwapFees)
	if !ok || !ok2 {
		return p, fmt.Errorf("%w: static extra %s", ErrInvalidPoolRecord, p.StaticExtra)
	}
	quotes := p.Tokens[1:]

	var (
		config        tuple[rpcPoolConfig]
		listed        []common.Address
		baseReserve   *big.Int
		baseDeposited *big.Int
		exposures     []rpcExposure
		prices        []rpcPrice
		feeConfigs    = make([]tuple[rpcPoolFeeConfig], len(quotes))
		quoteReserves = make([]*big.Int, len(quotes))
	)
	// The calls before firstQuoteCall must succeed. Each quote token then has two calls that may
	// revert: its fee config, then its reserve.
	const (
		firstQuoteCall = 6
		callsPerQuote  = 2
	)
	req := t.ethrpcClient.NewRequest().SetContext(ctx).
		AddCall(&ethrpc.Call{ABI: swapFeesABI, Target: staticExtra.SwapFees, Method: swapFeesMethodGetAllExposures},
			[]any{&exposures}).
		AddCall(&ethrpc.Call{ABI: oracleABI, Target: staticExtra.Oracle, Method: oracleMethodGetAllPrices},
			[]any{&prices}).
		AddCall(&ethrpc.Call{ABI: poolABI, Target: p.Address, Method: poolMethodGetConfig}, []any{&config}).
		AddCall(&ethrpc.Call{ABI: poolABI, Target: p.Address, Method: poolMethodGetQuoteTokens}, []any{&listed}).
		AddCall(&ethrpc.Call{ABI: poolABI, Target: p.Address, Method: poolMethodGetBaseReserve}, []any{&baseReserve}).
		AddCall(&ethrpc.Call{ABI: poolABI, Target: p.Address, Method: poolMethodGetBaseDeposited},
			[]any{&baseDeposited})
	for i, quote := range quotes {
		address := common.HexToAddress(quote.Address)
		// getPoolFeeConfig reverts for a quote token the pool has no fee config for, which cannot
		// swap. getQuoteReserve reverts for a token that was removed and has no reserve left.
		req.AddCall(&ethrpc.Call{ABI: swapFeesABI, Target: staticExtra.SwapFees, Method: swapFeesMethodGetPoolFeeConfig,
			Params: []any{common.HexToAddress(p.Address), address}}, []any{&feeConfigs[i]}).
			AddCall(&ethrpc.Call{ABI: poolABI, Target: p.Address, Method: poolMethodGetQuoteReserve,
				Params: []any{address}}, []any{&quoteReserves[i]})
	}
	resp, err := req.TryBlockAndAggregate()
	if err != nil {
		return p, fmt.Errorf("bolt-prop: pool state: %w", err)
	}
	for i, ok := range resp.Result[:firstQuoteCall] {
		if !ok {
			return p, fmt.Errorf("bolt-prop: pool state: call %d reverted", i)
		}
	}
	base := config.Value.BaseToken
	if base != common.HexToAddress(p.Tokens[0].Address) {
		return p, fmt.Errorf("%w: the pool's base token is %s", ErrInvalidPoolRecord, base)
	}
	// The admin can point the pool at another oracle or swap fees contract. What was read from
	// the old ones does not apply, so nothing swaps until the next refresh reads the new ones.
	current := config.Value.OracleAddress == oracle && config.Value.SwapFeesAddress == swapFees
	if !current {
		staticBytes, err := json.Marshal(StaticExtra{
			Oracle:   hexutil.Encode(config.Value.OracleAddress[:]),
			SwapFees: hexutil.Encode(config.Value.SwapFeesAddress[:]),
		})
		if err != nil {
			return p, err
		}
		p.StaticExtra = string(staticBytes)
	}

	baseDeposited256, overflow := uint256.FromBig(baseDeposited)
	if overflow {
		return p, ErrOverflow
	}
	extra := Extra{
		BaseDeposited: baseDeposited256,
		Quotes:        make([]*QuoteState, len(quotes)),
		PriceGraceMs:  uint64(t.cfg.priceGrace().Milliseconds()),
	}
	reserves := make(entity.PoolReserves, len(p.Tokens))
	swappable := false
	for i, quote := range quotes {
		feeConfigCall := firstQuoteCall + callsPerQuote*i
		reserves[i+1] = "0"
		if resp.Result[feeConfigCall+1] {
			reserves[i+1] = quoteReserves[i].String()
		}
		address := common.HexToAddress(quote.Address)
		if !current || !resp.Result[feeConfigCall] || !slices.Contains(listed, address) {
			continue
		}
		state := newQuoteState(base, address, prices, exposures)
		if state == nil {
			continue
		}
		fee := feeConfigs[i].Value
		state.Fee = FeeConfig{
			LpRate:        fee.LpRate,
			ProtocolRate:  fee.ProtocolRate,
			MinRate:       fee.DynamicFee.MinRate,
			MaxRate:       fee.DynamicFee.MaxRate,
			RampDepletion: fee.DynamicFee.RampDepletion,
		}
		extra.Quotes[i], swappable = state, true
	}
	// With nothing to swap the base reserve is zero, so the route finder skips the pool.
	reserves[0] = "0"
	if swappable {
		reserves[0] = baseReserve.String()
	}
	// A quote token listed since the record was made joins it here. The next refresh reads its
	// reserve and its quote state.
	tokens := p.Tokens
	for _, address := range listed {
		if slices.ContainsFunc(tokens, func(token *entity.PoolToken) bool {
			return common.HexToAddress(token.Address) == address
		}) {
			continue
		}
		tokens = append(slices.Clip(tokens), &entity.PoolToken{Address: hexutil.Encode(address[:]), Swappable: true})
		reserves = append(reserves, "0")
		extra.Quotes = append(extra.Quotes, nil)
	}
	p.Tokens = tokens

	extraBytes, err := json.Marshal(&extra)
	if err != nil {
		return p, err
	}
	p.Extra = string(extraBytes)
	p.Reserves = reserves
	p.BlockNumber = resp.BlockNumber.Uint64()
	p.Timestamp = time.Now().Unix()
	return p, nil
}

// newQuoteState finds the pair's price and exposure entry in either orientation, as
// PriceOracle.getSwapPrice and Exposure._pairEntry do. It is nil when either is missing.
func newQuoteState(base, quote common.Address, prices []rpcPrice, exposures []rpcExposure) *QuoteState {
	var state QuoteState
	for _, price := range prices {
		pairBase, pairQuote := price.Pair.Base.Addr, price.Pair.Quote.Addr
		// A pair that was never posted has a zero bid and ask.
		if price.Bid.Sign() == 0 || price.Ask.Sign() == 0 {
			continue
		}
		side := price.Bid
		if pairBase == base && pairQuote == quote {
			state.IsAsk, side = true, price.Ask
		} else if pairBase != quote || pairQuote != base {
			continue
		}
		state.Price, _ = uint256.FromBig(side)
		state.ExpiryMs = price.ExpiryTimeMs
		break
	}
	if state.Price == nil {
		return nil
	}
	// The entry stored as (base, quote) comes first, as on-chain.
	var entry *rpcExposure
	for i, exposure := range exposures {
		if exposure.Base == base && exposure.Quote == quote {
			entry, state.IsQuotePool = &exposures[i], false
			break
		} else if exposure.Base == quote && exposure.Quote == base {
			entry, state.IsQuotePool = &exposures[i], true
		}
	}
	if entry == nil {
		return nil
	}
	state.SwapExposure, state.HedgedExposure = new(int256.Int), new(int256.Int)
	state.SwapExposure.SetFromBig(entry.Entry.SwapExposure)
	state.HedgedExposure.SetFromBig(entry.Entry.HedgedExposure)
	return &state
}
