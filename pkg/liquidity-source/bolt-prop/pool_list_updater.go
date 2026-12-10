package boltprop

import (
	"context"
	"fmt"
	"time"

	"github.com/KyberNetwork/ethrpc"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/goccy/go-json"

	"github.com/KyberNetwork/kyberswap-dex-lib/pkg/entity"
	poollist "github.com/KyberNetwork/kyberswap-dex-lib/pkg/source/pool/list"
)

type PoolsListUpdater struct {
	cfg          *Config
	ethrpcClient *ethrpc.Client
}

var _ = poollist.RegisterFactoryCE1(DexType, NewPoolsListUpdater)

func NewPoolsListUpdater(cfg *Config, ethrpcClient *ethrpc.Client) (*PoolsListUpdater, error) {
	if _, ok := parseNonzeroAddress(cfg.SwapFeesAddress); !ok {
		return nil, fmt.Errorf("%w: %q", ErrInvalidSwapFeesAddress, cfg.SwapFeesAddress)
	}
	return &PoolsListUpdater{cfg: cfg, ethrpcClient: ethrpcClient}, nil
}

// GetNewPools returns the pools with a fee config on SwapFees since the last discovery. A pool with
// no quote token yet is left for a later run.
func (u *PoolsListUpdater) GetNewPools(ctx context.Context, metadataBytes []byte) ([]entity.Pool, []byte, error) {
	var meta poolsListUpdaterMetadata
	if len(metadataBytes) > 0 {
		if err := json.Unmarshal(metadataBytes, &meta); err != nil {
			return nil, metadataBytes, fmt.Errorf("bolt-prop: decode metadata: %w", err)
		}
	}

	// One entry per pool and quote token, so a pool shows up once per fee config.
	var feeConfigs []rpcPoolQuote
	if _, err := u.ethrpcClient.NewRequest().SetContext(ctx).AddCall(&ethrpc.Call{
		ABI:    swapFeesABI,
		Target: u.cfg.SwapFeesAddress,
		Method: swapFeesMethodGetAllPoolFeeConfigs,
	}, []any{&feeConfigs}).Call(); err != nil {
		return nil, metadataBytes, fmt.Errorf("bolt-prop: getAllPoolFeeConfigs: %w", err)
	}

	known := make(map[string]struct{}, len(meta.KnownPools))
	for _, pool := range meta.KnownPools {
		known[pool] = struct{}{}
	}
	seen := make(map[common.Address]struct{}, len(feeConfigs))
	var listed, added []string
	for _, feeConfig := range feeConfigs {
		if _, ok := seen[feeConfig.Pool]; ok {
			continue
		}
		seen[feeConfig.Pool] = struct{}{}
		address := hexutil.Encode(feeConfig.Pool[:])
		if _, ok := known[address]; ok {
			listed = append(listed, address)
		} else {
			added = append(added, address)
		}
	}

	configs := make([]tuple[rpcPoolConfig], len(added))
	quoteTokens := make([][]common.Address, len(added))
	if len(added) > 0 {
		req := u.ethrpcClient.NewRequest().SetContext(ctx)
		for i, pool := range added {
			req.AddCall(&ethrpc.Call{ABI: poolABI, Target: pool, Method: poolMethodGetConfig},
				[]any{&configs[i]})
			req.AddCall(&ethrpc.Call{ABI: poolABI, Target: pool, Method: poolMethodGetQuoteTokens},
				[]any{&quoteTokens[i]})
		}
		if _, err := req.Aggregate(); err != nil {
			return nil, metadataBytes, fmt.Errorf("bolt-prop: pool config: %w", err)
		}
	}

	now := time.Now().Unix()
	pools := make([]entity.Pool, 0, len(added))
	for i, pool := range added {
		if len(quoteTokens[i]) == 0 {
			continue
		}
		base := configs[i].Value.BaseToken
		staticExtra, err := json.Marshal(StaticExtra{
			Oracle:   hexutil.Encode(configs[i].Value.OracleAddress[:]),
			SwapFees: hexutil.Encode(configs[i].Value.SwapFeesAddress[:]),
		})
		if err != nil {
			return nil, metadataBytes, err
		}
		tokens := []*entity.PoolToken{{Address: hexutil.Encode(base[:]), Swappable: true}}
		reserves := entity.PoolReserves{"0"} // The tracker sets the reserves on the first refresh.
		for _, quote := range quoteTokens[i] {
			tokens = append(tokens, &entity.PoolToken{Address: hexutil.Encode(quote[:]), Swappable: true})
			reserves = append(reserves, "0")
		}
		pools = append(pools, entity.Pool{
			Address:     pool,
			Exchange:    u.cfg.DexID,
			Type:        DexType,
			Timestamp:   now,
			Reserves:    reserves,
			Tokens:      tokens,
			StaticExtra: string(staticExtra),
		})
		listed = append(listed, pool)
	}

	newMeta, err := json.Marshal(poolsListUpdaterMetadata{KnownPools: listed})
	if err != nil {
		return nil, metadataBytes, err
	}
	return pools, newMeta, nil
}
