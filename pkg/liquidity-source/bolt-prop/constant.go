package boltprop

import (
	"errors"
	"time"

	"github.com/holiman/uint256"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/valueobject"
)

const (
	DexType = valueobject.ExchangeBoltProp

	swapFeesMethodGetAllPoolFeeConfigs = "getAllPoolFeeConfigs"
	swapFeesMethodGetPoolFeeConfig     = "getPoolFeeConfig"
	swapFeesMethodGetAllExposures      = "getAllExposures"
	poolMethodGetConfig                = "getConfig"
	poolMethodGetQuoteTokens           = "getQuoteTokens"
	poolMethodGetBaseReserve           = "getBaseReserve"
	poolMethodGetBaseDeposited         = "getBaseDeposited"
	poolMethodGetQuoteReserve          = "getQuoteReserve"
	oracleMethodGetAllPrices           = "getAllPrices"

	// BoltAdapter.executeBolt on Arbitrum at block 528,909,000: 188,508 buying WETH and 191,417
	// buying USDC.
	defaultGas = 190_000

	defaultPriceGrace = 30 * time.Second
)

var (
	scale     = uint256.NewInt(1e18)
	maxInt128 = new(uint256.Int).SubUint64(new(uint256.Int).Lsh(uint256.NewInt(1), 127), 1)

	ErrInvalidSwapFeesAddress = errors.New("bolt-prop: invalid swap fees address")
	ErrInvalidPoolRecord      = errors.New("bolt-prop: invalid pool record")
	ErrInvalidToken           = errors.New("bolt-prop: the pool only sells its base token for a quote token")
	ErrInvalidAmount          = errors.New("bolt-prop: invalid amount")
	ErrQuoteNotSupported      = errors.New("bolt-prop: the quote token cannot be swapped")
	ErrPriceStale             = errors.New("bolt-prop: the price has expired")
	ErrInsufficientBase       = errors.New("bolt-prop: the swap is larger than the base reserve")
	ErrInsufficientOutput     = errors.New("bolt-prop: the swap has no output")
	ErrFeesExceedBaseValue    = errors.New("bolt-prop: the fees exceed the base value")
	ErrInvalidFeeConfig       = errors.New("bolt-prop: invalid fee config")
	ErrOverflow               = errors.New("bolt-prop: overflow")
)
