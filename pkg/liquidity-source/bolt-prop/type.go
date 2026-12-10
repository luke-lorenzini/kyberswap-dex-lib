package boltprop

import (
	"math/big"

	"github.com/KyberNetwork/int256"
	"github.com/ethereum/go-ethereum/common"
	"github.com/holiman/uint256"
)

// FeeConfig is SwapFees' FeeConfig of the pool and one quote token. Every rate is a fraction
// scaled by 1e18.
type FeeConfig struct {
	LpRate        uint64 `json:"lpRate"`
	ProtocolRate  uint64 `json:"protocolRate"`
	MinRate       uint64 `json:"minRate"`
	MaxRate       uint64 `json:"maxRate"`
	RampDepletion uint64 `json:"rampDepletion"`
}

// QuoteState is what a swap paying one quote token reads: the pool's fee config for the token, the
// oracle price of the pair and the pair's exposure entry.
type QuoteState struct {
	Fee FeeConfig `json:"fee"`
	// Price is the ask when IsAsk, else the bid: raw quote units per raw base unit of the oracle
	// pair, scaled by 1e18.
	Price *uint256.Int `json:"price"`
	// IsAsk is whether the oracle stores the pair as (pool base, quote token).
	IsAsk    bool   `json:"isAsk"`
	ExpiryMs uint64 `json:"expiryMs"`
	// IsQuotePool is whether the exposure entry is stored as (quote token, pool base).
	IsQuotePool    bool        `json:"isQuotePool"`
	SwapExposure   *int256.Int `json:"swapExposure"`
	HedgedExposure *int256.Int `json:"hedgedExposure"`
}

// StaticExtra names the contracts the tracker reads besides the pool. The tracker replaces it when
// the pool's config names others.
type StaticExtra struct {
	Oracle   string `json:"oracle"`
	SwapFees string `json:"swapFees"`
}

// Extra is the pool state at the record's block. The base reserve is reserve 0.
type Extra struct {
	BaseDeposited *uint256.Int `json:"baseDeposited"`
	// Quotes follows the record's tokens from index 1. An entry is nil when a swap paying that
	// token would revert: the token is no longer listed, the pool has no fee config for it, or the
	// pair has no price or no exposure entry.
	Quotes       []*QuoteState `json:"quotes"`
	PriceGraceMs uint64        `json:"priceGraceMs"`
}

// SwapInfo is what UpdateBalance needs beyond the amounts.
type SwapInfo struct {
	ProtocolFee  *uint256.Int `json:"protocolFee"`
	SwapExposure *int256.Int  `json:"swapExposure"`
}

type PoolMeta struct {
	BlockNumber uint64 `json:"blockNumber"`
}

// The discovery cursor is a set because a pool's fee configs can be removed.
type poolsListUpdaterMetadata struct {
	KnownPools []string `json:"knownPools"`
}

// The ABI decoder writes a single tuple result into the first field.
type tuple[T any] struct {
	Value T
}

type rpcPoolConfig struct {
	AdminAddress                common.Address
	BaseToken                   common.Address
	OracleAddress               common.Address
	SwapFeesAddress             common.Address
	ProtocolFeeRecipientAddress common.Address
}

type rpcPoolQuote struct {
	Pool  common.Address
	Quote common.Address
}

type rpcPoolFeeConfig struct {
	LpRate       uint64
	ProtocolRate uint64
	DynamicFee   struct {
		MinRate       uint64
		MaxRate       uint64
		RampDepletion uint64
	}
}

type rpcExposure struct {
	Base  common.Address
	Quote common.Address
	Entry struct {
		SwapExposure   *big.Int
		HedgedExposure *big.Int
	}
}

type rpcAsset struct {
	Addr      common.Address
	Precision uint8
}

type rpcPrice struct {
	Pair struct {
		Base  rpcAsset
		Quote rpcAsset
	}
	Bid          *big.Int
	Ask          *big.Int
	ExpiryTimeMs uint64
}
