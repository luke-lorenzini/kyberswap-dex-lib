package boltprop

import _ "embed"

//go:embed abis/LiquidityPool.json
var poolABIData []byte

//go:embed abis/SwapFees.json
var swapFeesABIData []byte

//go:embed abis/PriceOracle.json
var oracleABIData []byte
