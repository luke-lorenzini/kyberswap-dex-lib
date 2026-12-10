package boltprop

import (
	"math/big"
	"slices"
	"testing"

	"github.com/KyberNetwork/ethrpc"
	"github.com/KyberNetwork/int256"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/goccy/go-json"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/util/testutil"
	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/valueobject"
)

// TestLiveParity lists and tracks the Arbitrum pools, then checks CalcAmountOut against the pool's
// simulateSwap on the same state, to the wei.
func TestLiveParity(t *testing.T) {
	client := testutil.DialLive(t, testutil.LiveURL(t, "BOLT_PROP_ARBITRUM_RPC_URL"))
	cfg := &Config{DexID: DexType, ChainID: valueobject.ChainIDArbitrumOne, SwapFeesAddress: arbitrumSwapFees}
	u, err := NewPoolsListUpdater(cfg, client.Ethrpc)
	require.NoError(t, err)
	pools, _, err := u.GetNewPools(t.Context(), nil)
	require.NoError(t, err)
	require.NotEmpty(t, pools)
	tracker, err := NewPoolTracker(cfg, client.Ethrpc)
	require.NoError(t, err)

	compared := 0
	for _, listed := range pools {
		// The tracker reads at the latest block and so does the check below. A refresh on each
		// side that finds the same state shows that all three saw one state.
		for attempt := 0; ; attempt++ {
			require.Less(t, attempt, 10, "the pool state kept changing")
			p, err := tracker.GetNewPoolState(t.Context(), listed, pool.GetNewPoolStateParams{})
			require.NoError(t, err, listed.Address)
			require.NotZero(t, p.BlockNumber)
			sim, err := NewPoolSimulator(pool.FactoryParams{EntityPool: p})
			require.NoError(t, err)

			type simulated struct{ BaseOut, ProtocolFee, LpFee, DynamicFee *big.Int }
			var (
				tokensIn  []string
				amountsIn []*big.Int
				chain     []*simulated
			)
			req := client.Ethrpc.NewRequest().SetContext(t.Context())
			for i, q := range sim.Quotes {
				if q == nil {
					continue
				}
				maxIn, err := q.maxQuoteIn(sim.BaseReserve)
				require.NoError(t, err)
				// From a dust amount up to past the base reserve.
				for _, bps := range []uint64{0, 1, 10, 100, 1_000, 5_000, 9_000, 10_000, 10_001} {
					amountIn := new(big.Int).Mul(maxIn.ToBig(), new(big.Int).SetUint64(bps))
					amountIn.Div(amountIn, big.NewInt(10_000)).Add(amountIn, big.NewInt(1))
					tokensIn, amountsIn, chain = append(tokensIn, sim.Info.Tokens[i+1]), append(amountsIn, amountIn),
						append(chain, &simulated{})
					req.AddCall(&ethrpc.Call{ABI: poolABI, Target: p.Address, Method: "simulateSwap",
						Params: []any{common.HexToAddress(sim.Info.Tokens[i+1]), amountIn, common.Address{}}},
						[]any{chain[len(chain)-1]})
				}
			}

			// Exact out: the chain at CalcAmountIn's answer covers the target and one wei less does not.
			// Past the base reserve the answer is the largest swap, and one wei more reverts.
			type exactOut struct {
				token                 string
				want, in, fee, remain *big.Int // remain is nil when the target is filled
				at, beside            int      // indexes into chain; beside is -1 without a call
			}
			var exactOuts []exactOut
			addSimulateSwap := func(token string, amountIn *big.Int) int {
				chain = append(chain, &simulated{})
				req.AddCall(&ethrpc.Call{ABI: poolABI, Target: p.Address, Method: "simulateSwap",
					Params: []any{common.HexToAddress(token), amountIn, common.Address{}}},
					[]any{chain[len(chain)-1]})
				return len(chain) - 1
			}
			for i, q := range sim.Quotes {
				if q == nil {
					continue
				}
				token := sim.Info.Tokens[i+1]
				maxIn, err := q.maxQuoteIn(sim.BaseReserve)
				require.NoError(t, err)
				var wants []*big.Int
				for _, bps := range []uint64{10, 5_000, 10_000} {
					amountIn := new(big.Int).Mul(maxIn.ToBig(), new(big.Int).SetUint64(bps))
					amountIn.Div(amountIn, big.NewInt(10_000))
					out, err := sim.CalcAmountOut(pool.CalcAmountOutParams{
						TokenAmountIn: pool.TokenAmount{Token: token, Amount: amountIn},
						TokenOut:      sim.Info.Tokens[0],
					})
					require.NoError(t, err, "%s in=%s", p.Address, amountIn)
					wants = append(wants, out.TokenAmountOut.Amount)
				}
				wants = append(wants, new(big.Int).Add(wants[len(wants)-1], big.NewInt(1)))
				for _, want := range wants {
					got, err := sim.CalcAmountIn(pool.CalcAmountInParams{
						TokenAmountOut: pool.TokenAmount{Token: sim.Info.Tokens[0], Amount: want},
						TokenIn:        token,
					})
					require.NoError(t, err, "%s want=%s", p.Address, want)
					c := exactOut{token: token, want: want, in: got.TokenAmountIn.Amount, fee: got.Fee.Amount, beside: -1}
					c.at = addSimulateSwap(token, c.in)
					if got.RemainingTokenAmountOut != nil && got.RemainingTokenAmountOut.Amount.Sign() > 0 {
						c.remain = got.RemainingTokenAmountOut.Amount
						c.beside = addSimulateSwap(token, new(big.Int).Add(c.in, big.NewInt(1)))
					} else if c.in.Cmp(big.NewInt(1)) > 0 {
						c.beside = addSimulateSwap(token, new(big.Int).Sub(c.in, big.NewInt(1)))
					}
					exactOuts = append(exactOuts, c)
				}
			}
			resp, err := req.TryAggregate()
			require.NoError(t, err)
			after, err := tracker.GetNewPoolState(t.Context(), listed, pool.GetNewPoolStateParams{})
			require.NoError(t, err)
			if after.Extra != p.Extra || !slices.Equal(after.Reserves, p.Reserves) {
				continue
			}

			record, err := json.Marshal(p)
			require.NoError(t, err)
			t.Logf("%s", record)
			for i, amountIn := range amountsIn {
				got, simErr := sim.CalcAmountOut(pool.CalcAmountOutParams{
					TokenAmountIn: pool.TokenAmount{Token: tokensIn[i], Amount: amountIn},
					TokenOut:      sim.Info.Tokens[0],
				})
				if !resp.Result[i] {
					require.Error(t, simErr, "%s in=%s reverts on chain", p.Address, amountIn)
					t.Logf("%s in=%s: reverts, simulator: %v", p.Address, amountIn, simErr)
				} else {
					require.NoError(t, simErr, "%s in=%s chain=%s", p.Address, amountIn, chain[i].BaseOut)
					require.Equal(t, chain[i].BaseOut.String(), got.TokenAmountOut.Amount.String(), "%s in=%s",
						p.Address, amountIn)
					fees := new(big.Int).Add(chain[i].ProtocolFee, chain[i].LpFee)
					require.Equal(t, fees.Add(fees, chain[i].DynamicFee).String(), got.Fee.Amount.String())
					t.Logf("%s in=%s out=%s dynamicFee=%s", p.Address, amountIn, chain[i].BaseOut,
						chain[i].DynamicFee)
				}
				compared++
			}
			for _, c := range exactOuts {
				require.True(t, resp.Result[c.at], "%s want=%s in=%s reverts on chain", p.Address, c.want, c.in)
				at := chain[c.at]
				fees := new(big.Int).Add(at.ProtocolFee, at.LpFee)
				require.Equal(t, fees.Add(fees, at.DynamicFee).String(), c.fee.String(), "%s in=%s", p.Address, c.in)
				if c.remain == nil {
					require.GreaterOrEqual(t, at.BaseOut.Cmp(c.want), 0, "%s want=%s in=%s chain=%s", p.Address,
						c.want, c.in, at.BaseOut)
					if c.beside >= 0 {
						require.True(t, !resp.Result[c.beside] || chain[c.beside].BaseOut.Cmp(c.want) < 0,
							"%s want=%s: in-1 also covers it on chain", p.Address, c.want)
					}
				} else {
					require.Equal(t, c.want.String(), new(big.Int).Add(at.BaseOut, c.remain).String(),
						"%s want=%s in=%s", p.Address, c.want, c.in)
					require.False(t, resp.Result[c.beside], "%s in+1=%s does not revert on chain", p.Address, c.in)
				}
				t.Logf("%s want=%s in=%s out=%s remaining=%v", p.Address, c.want, c.in, at.BaseOut, c.remain)
				compared++
			}
			break
		}
	}
	require.NotZero(t, compared)
}

// The ERC-7201 bases of SwapFees' two storage structs, from evm-outpost's Exposure.sol and SwapFees.sol
// (v1.20.0), with the field offset of the mapping the test overrides.
const (
	exposureStorage  = "0x58f2fce1b8d8e11133c1b0e522f1aaeb590e443af5d8933d6bdb5717978f7b00"
	entriesOffset    = 3
	swapFeesStorage  = "0x08e8587e15d344561e4e07e10c26664010ff7be49039d36611fcc05ac65fe700"
	feeConfigsOffset = 7
)

// TestLiveParityDynamicFee overrides the pair's exposure and the pool's fee config for the quote token in SwapFees storage,
// on chain and in the simulator alike, so the short and the ramp cases run whatever the live state is.
// Like TestLiveParity it reads at the latest block and refreshes on both sides to show one state.
func TestLiveParityDynamicFee(t *testing.T) {
	client := testutil.DialLive(t, testutil.LiveURL(t, "BOLT_PROP_ARBITRUM_RPC_URL"))
	cfg := &Config{DexID: DexType, ChainID: valueobject.ChainIDArbitrumOne, SwapFeesAddress: arbitrumSwapFees}
	u, err := NewPoolsListUpdater(cfg, client.Ethrpc)
	require.NoError(t, err)
	pools, _, err := u.GetNewPools(t.Context(), nil)
	require.NoError(t, err)
	require.NotEmpty(t, pools)
	tracker, err := NewPoolTracker(cfg, client.Ethrpc)
	require.NoError(t, err)

	// Every fee term is non-zero, and the ramp ends at a quarter of the base deposited, so the larger
	// trades run past it.
	fee := FeeConfig{LpRate: 1e14, ProtocolRate: 5e13, MinRate: 1e15, MaxRate: 1e16, RampDepletion: 25e16}
	rates := feeConfigWords(&fee)
	type forcedCase struct {
		q        *QuoteState
		sim      *PoolSimulator
		token    string
		long     *int256.Int
		amountIn *big.Int
		elem     int
	}
	var compared, pastRamp, crossesFlat int
	for _, listed := range pools {
		for attempt := 0; ; attempt++ {
			require.Less(t, attempt, 10, "the pool state kept changing")
			p, err := tracker.GetNewPoolState(t.Context(), listed, pool.GetNewPoolStateParams{})
			require.NoError(t, err, listed.Address)
			sim, err := NewPoolSimulator(pool.FactoryParams{EntityPool: p})
			require.NoError(t, err)
			var staticExtra StaticExtra
			require.NoError(t, json.Unmarshal([]byte(p.StaticExtra), &staticExtra))
			swapFees := common.HexToAddress(staticExtra.SwapFees)
			base := common.HexToAddress(sim.Info.Tokens[0])
			storageAt := func(slot common.Hash) rpc.BatchElem {
				return rpc.BatchElem{Method: "eth_getStorageAt", Args: []any{swapFees, slot, "latest"},
					Result: new(common.Hash)}
			}

			// The layout check reads the slots the cases override: they must hold what the tracker read.
			var elems []rpc.BatchElem
			entries := map[int]int{} // a quote's index to its entry slot's read
			configs := map[int]int{} // a quote's index to the first of its fee config slots' reads
			var cases []forcedCase
			for i, q := range sim.Quotes {
				if q == nil {
					continue
				}
				token := sim.Info.Tokens[i+1]
				configSlot := mappingSlot(crypto.Keccak256(common.HexToAddress(p.Address).Bytes(),
					common.HexToAddress(token).Bytes()), swapFeesStorage, feeConfigsOffset)
				configSlot2 := nextSlot(configSlot)
				configs[i] = len(elems)
				elems = append(elems, storageAt(configSlot), storageAt(configSlot2))
				pairBase, pairQuote := base, common.HexToAddress(token)
				if q.IsQuotePool {
					pairBase, pairQuote = pairQuote, pairBase
				}
				entrySlot := mappingSlot(crypto.Keccak256(pairBase.Bytes(), pairQuote.Bytes()), exposureStorage,
					entriesOffset)
				entries[i] = len(elems)
				elems = append(elems, storageAt(entrySlot))

				maxIn, err := q.maxQuoteIn(sim.BaseReserve)
				require.NoError(t, err)
				maxMove := maxIn
				if !q.IsQuotePool {
					maxMove, err = q.baseValueOf(&maxIn)
					require.NoError(t, err)
				}
				// long is the pool's position in move units before the trade: short by the largest move,
				// flat, and long by half of it, which the larger trades cross.
				var half int256.Int
				half.Rsh((*int256.Int)(&maxMove), 1)
				for _, long := range []*int256.Int{new(int256.Int).Neg((*int256.Int)(&maxMove)), int256.NewInt(0),
					&half} {
					live := long.Clone()
					if q.IsQuotePool {
						live.Neg(live)
					}
					newHedged := new(int256.Int).Sub(live, q.SwapExposure)
					require.True(t, fitsInt128(newHedged))

					forced := sim.CloneState().(*PoolSimulator)
					state := *forced.Quotes[i]
					state.Fee = fee
					state.HedgedExposure = newHedged
					forced.Quotes[i] = &state

					override := map[common.Address]map[string]map[common.Hash]common.Hash{swapFees: {"stateDiff": {
						entrySlot:   exposureWord(q.SwapExposure, newHedged),
						configSlot:  rates[0],
						configSlot2: rates[1],
					}}}
					for _, bps := range []uint64{0, 1, 10, 100, 1_000, 5_000, 9_000, 10_000, 10_001} {
						amountIn := new(big.Int).Mul(maxIn.ToBig(), new(big.Int).SetUint64(bps))
						amountIn.Div(amountIn, big.NewInt(10_000)).Add(amountIn, big.NewInt(1))
						data, err := poolABI.Pack("simulateSwap", common.HexToAddress(token), amountIn, common.Address{})
						require.NoError(t, err)
						cases = append(cases, forcedCase{q: q, sim: forced, token: token, long: long,
							amountIn: amountIn, elem: len(elems)})
						elems = append(elems, rpc.BatchElem{
							Method: "eth_call",
							Args: []any{map[string]any{"to": common.HexToAddress(p.Address), "data": hexutil.Bytes(data)},
								"latest", override},
							Result: new(hexutil.Bytes),
						})
					}
				}
			}
			require.NoError(t, client.RPC.BatchCallContext(t.Context(), elems))
			after, err := tracker.GetNewPoolState(t.Context(), listed, pool.GetNewPoolStateParams{})
			require.NoError(t, err)
			if after.Extra != p.Extra || !slices.Equal(after.Reserves, p.Reserves) {
				continue
			}

			for i, j := range configs {
				require.NoError(t, elems[j].Error)
				require.NoError(t, elems[j+1].Error)
				require.Equal(t, sim.Quotes[i].Fee, feeConfigOf(*elems[j].Result.(*common.Hash),
					*elems[j+1].Result.(*common.Hash)), "%s fee config slots", p.Address)
			}
			for i, j := range entries {
				require.NoError(t, elems[j].Error)
				swap, hedged := exposureOf(*elems[j].Result.(*common.Hash))
				require.Equal(t, sim.Quotes[i].SwapExposure.Dec(), swap.Dec(), "%s swap exposure slot", p.Address)
				require.Equal(t, sim.Quotes[i].HedgedExposure.Dec(), hedged.Dec(), "%s hedged exposure slot",
					p.Address)
			}

			for _, c := range cases {
				got, simErr := c.sim.CalcAmountOut(pool.CalcAmountOutParams{
					TokenAmountIn: pool.TokenAmount{Token: c.token, Amount: c.amountIn},
					TokenOut:      sim.Info.Tokens[0],
				})
				elem := elems[c.elem]
				if elem.Error != nil {
					require.ErrorContains(t, elem.Error, "execution reverted", "%s in=%s", p.Address, c.amountIn)
					require.Error(t, simErr, "%s long=%s in=%s reverts on chain", p.Address, c.long.Dec(), c.amountIn)
					compared++
					continue
				}
				out, err := poolABI.Unpack("simulateSwap", *elem.Result.(*hexutil.Bytes))
				require.NoError(t, err)
				baseOut, protocolFee, lpFee, dynamicFee := out[0].(*big.Int), out[1].(*big.Int), out[2].(*big.Int),
					out[3].(*big.Int)
				require.NoError(t, simErr, "%s long=%s in=%s chain=%s", p.Address, c.long.Dec(), c.amountIn, baseOut)
				require.Equal(t, baseOut.String(), got.TokenAmountOut.Amount.String(), "%s long=%s in=%s",
					p.Address, c.long.Dec(), c.amountIn)
				fees := new(big.Int).Add(protocolFee, lpFee)
				require.Equal(t, fees.Add(fees, dynamicFee).String(), got.Fee.Amount.String(), "%s long=%s in=%s",
					p.Address, c.long.Dec(), c.amountIn)
				t.Logf("%s long=%s in=%s out=%s dynamicFee=%s", p.Address, c.long.Dec(), c.amountIn, baseOut,
					dynamicFee)
				compared++

				if dynamicFee.Sign() == 0 {
					continue
				}
				if c.long.Sign() > 0 {
					crossesFlat++
				}
				quoteIn, _ := uint256.FromBig(c.amountIn)
				baseValue, err := c.q.baseValueOf(quoteIn)
				require.NoError(t, err)
				if pastRampEnd(&fee, sim.BaseReserve, sim.BaseDeposited, &baseValue) {
					pastRamp++
				}
			}
			break
		}
	}
	require.NotZero(t, compared)
	require.NotZero(t, crossesFlat, "no trade crossed flat with a dynamic fee")
	require.NotZero(t, pastRamp, "no trade ran past the ramp with a dynamic fee")
}

// mappingSlot is the slot of key in the mapping at base+offset, as Solidity places it.
func mappingSlot(key []byte, base string, offset uint64) common.Hash {
	var slot uint256.Int
	slot.SetBytes(common.HexToHash(base).Bytes()).AddUint64(&slot, offset)
	field := slot.Bytes32()
	return crypto.Keccak256Hash(common.LeftPadBytes(key, 32), field[:])
}

func nextSlot(slot common.Hash) common.Hash {
	var next uint256.Int
	next.SetBytes(slot.Bytes()).AddUint64(&next, 1)
	return next.Bytes32()
}

// exposureWord packs an ExposureEntry: swapExposure in the low 128 bits, hedgedExposure in the high.
func exposureWord(swap, hedged *int256.Int) common.Hash {
	mask := new(uint256.Int).Rsh(new(uint256.Int).SetAllOne(), 128)
	var lo, hi uint256.Int
	lo.And((*uint256.Int)(swap), mask)
	hi.And((*uint256.Int)(hedged), mask).Lsh(&hi, 128)
	return hi.Or(&hi, &lo).Bytes32()
}

func exposureOf(word common.Hash) (swap, hedged *int256.Int) {
	var w, lo, hi uint256.Int
	w.SetBytes(word.Bytes())
	lo.And(&w, new(uint256.Int).Rsh(new(uint256.Int).SetAllOne(), 128))
	hi.Rsh(&w, 128)
	fifteen := uint256.NewInt(15) // int128 sign-extends from byte 15
	lo.ExtendSign(&lo, fifteen)
	hi.ExtendSign(&hi, fifteen)
	return (*int256.Int)(&lo), (*int256.Int)(&hi)
}

// feeConfigWords packs a FeeConfig: lpRate and protocolRate in one slot, the dynamic fee in the next.
func feeConfigWords(fee *FeeConfig) [2]common.Hash {
	var rates, dynamic, x uint256.Int
	rates.Or(uint256.NewInt(fee.LpRate), x.Lsh(uint256.NewInt(fee.ProtocolRate), 64))
	dynamic.Or(uint256.NewInt(fee.MinRate), x.Lsh(uint256.NewInt(fee.MaxRate), 64))
	dynamic.Or(&dynamic, x.Lsh(uint256.NewInt(fee.RampDepletion), 128))
	return [2]common.Hash{rates.Bytes32(), dynamic.Bytes32()}
}

// feeConfigOf unpacks the two words feeConfigWords packs.
func feeConfigOf(rates, dynamic common.Hash) FeeConfig {
	part := func(word common.Hash, shift uint) uint64 {
		var w uint256.Int
		return w.SetBytes(word.Bytes()).Rsh(&w, shift).Uint64()
	}
	return FeeConfig{
		LpRate:        part(rates, 0),
		ProtocolRate:  part(rates, 64),
		MinRate:       part(dynamic, 0),
		MaxRate:       part(dynamic, 64),
		RampDepletion: part(dynamic, 128),
	}
}

// pastRampEnd reports whether a trade of baseValue ends deeper than the ramp, as dynamicFee measures it.
func pastRampEnd(fee *FeeConfig, baseReserve, baseDeposited, baseValue *uint256.Int) bool {
	var rampEnd, depletion uint256.Int
	rampEnd.MulDivOverflow(uint256.NewInt(fee.RampDepletion), baseDeposited, scale)
	if baseDeposited.Gt(baseReserve) {
		depletion.Sub(baseDeposited, baseReserve)
	}
	depletion.Add(&depletion, baseValue)
	return depletion.Gt(&rampEnd)
}
