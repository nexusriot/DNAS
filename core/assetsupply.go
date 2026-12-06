package core

import "strings"

// Committed asset supply (UpgradeAssetSupply).
//
// The asset registry (assetindex.go) reports a total, but it is DERIVED state:
// rebuilt by walking blocks, committed by no header, and absent on a node that
// fast-synced past the issuance. A consensus rule cannot read it, which is why
// the only mint bound before this upgrade was on the issuer's own holding — and
// a holding cap does not bound a total (mint to the cap, transfer it away,
// mint again).
//
// So from the activation height each issuance writes a SUPPLY RECORD into the
// account state, the same way the name service keeps its records (name.go):
// under a reserved key no address can occupy (leading NUL, refused by
// CheckTxSanity) and hashed into the trie under its own domain tag (trieKeyFor),
// so a light client can prove an asset's total and whether it is fixed against
// a PoW-verified header. The record is an Account with Owner = issuer, Supply =
// the current total and Fixed = minting given up; its Balance, Nonce and Assets
// stay zero, so it moves no coin and no asset and the conservation check
// (conservation.go) is untouched.
//
// What it cannot do: an asset issued BEFORE the activation height has no
// record, because its total was never committed and the state alone cannot
// reconstruct it (a holder's balance is visible; the set of holders is not
// bounded by anything a rule could check). Such an asset keeps the old
// holding-capped mint rule and cannot be sealed. DESIGN §21 lists this.

const (
	// reservedKeyPrefix marks a state key that is not an address. Every
	// reserved family (names, asset supplies) starts with it.
	reservedKeyPrefix = "\x00"

	// assetSupplyKeyPrefix marks an asset supply record.
	assetSupplyKeyPrefix = "\x00asset:"
)

// isReservedKey reports whether k is a reserved (non-address) state key.
func isReservedKey(k string) bool { return strings.HasPrefix(k, reservedKeyPrefix) }

// assetSupplyKey is where an asset's supply record lives in the state.
func assetSupplyKey(id string) string { return assetSupplyKeyPrefix + id }

// isAssetSupplyKey reports whether k is an asset supply record's key.
func isAssetSupplyKey(k string) bool { return strings.HasPrefix(k, assetSupplyKeyPrefix) }

// assetIDFromSupplyKey recovers the asset id from a supply record's key.
func assetIDFromSupplyKey(k string) string { return strings.TrimPrefix(k, assetSupplyKeyPrefix) }

// AssetSupplyRecord is an asset's committed supply.
type AssetSupplyRecord struct {
	AssetID string `json:"asset_id"`
	Issuer  string `json:"issuer"`
	// Supply is the committed total: issued + minted − burned.
	Supply uint64 `json:"supply"`
	// Fixed means minting has been given up for good (a seal, or a
	// non-fungible issuance).
	Fixed bool `json:"fixed"`
}

// AssetSupply returns an asset's committed supply record. ok is false for an
// unknown asset and for one issued before UpgradeAssetSupply activated, whose
// total was never committed (the registry's derived total, Asset(id).Supply,
// is then the only figure available).
func (bc *Blockchain) AssetSupply(id string) (AssetSupplyRecord, bool) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	acc, ok := bc.state.Lookup(assetSupplyKey(id))
	if !ok {
		return AssetSupplyRecord{}, false
	}
	return AssetSupplyRecord{AssetID: id, Issuer: acc.Owner, Supply: acc.Supply, Fixed: acc.Fixed}, true
}
