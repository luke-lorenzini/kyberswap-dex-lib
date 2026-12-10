# Refreshes abis/ from an evm-outpost release: make abis [VERSION=v1.21.0]
# VERSION is the release the code is written against; bump it with the code, not on its own.
# Each file keeps only the entries it already has, so to use a new method, add its name to the
# file first. Fails without changing anything if the release lacks one of them.
# Needs gh with read access to the evm-outpost repo, and jq.
REPO    ?= phi-labs-ltd/evm-outpost
VERSION ?= v1.20.0
ABIS    := LiquidityPool PriceOracle SwapFees

# For each entry in the local file, the one release entry with its type and name.
PICK := .abi as $$abi | [$$want[0][] | . as $$w | [$$abi[] | select(.type == $$w.type and .name == $$w.name)] \
	| if length == 1 then .[0] else error("\($$w.type) \($$w.name): \(length) matches") end]

abis:
	@set -e; tmp=$$(mktemp -d); trap 'rm -rf $$tmp' EXIT; \
	echo "evm-outpost $(VERSION)"; \
	gh release download $(VERSION) -R $(REPO) -D $$tmp $(foreach a,$(ABIS),-p $(a).json); \
	for a in $(ABIS); do \
		jq --slurpfile want abis/$$a.json '$(PICK)' $$tmp/$$a.json > $$tmp/$$a.abi; \
	done; \
	for a in $(ABIS); do mv $$tmp/$$a.abi abis/$$a.json; done

.PHONY: abis
