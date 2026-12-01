package boltprop

import (
	"time"

	"github.com/KyberNetwork/blockchain-toolkit/time/durationjson"
	"github.com/ethereum/go-ethereum/common"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/valueobject"
)

type Config struct {
	DexID   string              `json:"dexID"`
	ChainID valueobject.ChainID `json:"chainId"`
	// SwapFeesAddress is the SwapFees contract, which lists the registered pools.
	SwapFeesAddress string `json:"swapFeesAddress"`
	// PriceGrace is how long past its on-chain expiry a tracked price still quotes. The feeder
	// posts a new price every few seconds, so the tracked one is usually just expired.
	PriceGrace durationjson.Duration `json:"priceGrace"`
}

func (c *Config) priceGrace() time.Duration {
	if c.PriceGrace.Duration > 0 {
		return c.PriceGrace.Duration
	}
	return defaultPriceGrace
}

func parseNonzeroAddress(raw string) (common.Address, bool) {
	if !common.IsHexAddress(raw) {
		return common.Address{}, false
	}
	address := common.HexToAddress(raw)
	return address, !valueobject.IsZeroAddress(address)
}
