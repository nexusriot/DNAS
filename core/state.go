package core

import (
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// The account state is committed in each block header as the root of a sparse
// Merkle trie keyed by address (trie.go, kept incrementally by statetrie.go), so
// a light client can *prove* an address's balance and nonce — or its absence —
// against a proof-of-work-verified header, not just that a transaction was
// included. A key's position is fixed by the key, so every node builds an
// identical trie, and each leaf binds the address to its (balance, nonce).

// stateLeaf is the trie leaf value committing one account: address, coin balance,
// nonce, and any asset balances (appended in sorted order so the encoding is
// deterministic). A coin-only account has no asset suffix, so its leaf — and
// therefore the whole state root for a coin-only chain — is byte-identical to
// before assets existed.
func stateLeaf(addr string, acc Account) string {
	s := fmt.Sprintf("%s|%d|%d", addr, acc.Balance, acc.Nonce)
	if len(acc.Assets) > 0 {
		ids := make([]string, 0, len(acc.Assets))
		for id := range acc.Assets {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		var b strings.Builder
		b.WriteString(s)
		for _, id := range ids {
			fmt.Fprintf(&b, "|%s:%d", id, acc.Assets[id])
		}
		s = b.String()
	}
	// A name record commits its owner and expiry. Appended only when set, so a
	// coin-only account's leaf — and the state root of a chain with no names —
	// is unchanged by the name service existing.
	if acc.Owner != "" || acc.Expires != 0 {
		s = fmt.Sprintf("%s|owner:%s|expires:%d", s, acc.Owner, acc.Expires)
	}
	// An asset supply record commits its total and whether it is fixed.
	// Appended only when set, so no existing leaf changes.
	if acc.Supply != 0 || acc.Fixed {
		s = fmt.Sprintf("%s|supply:%d|fixed:%t", s, acc.Supply, acc.Fixed)
	}
	// The credit height is committed only when set, so a chain that never
	// activated relative timelocks keeps every leaf it already had.
	if acc.CreditHeight != 0 {
		s = fmt.Sprintf("%s|credit:%d", s, acc.CreditHeight)
	}
	// A confidential commitment is appended only when set, so an account that
	// never shielded keeps the leaf it always had.
	if len(acc.ConfCommit) > 0 {
		s = fmt.Sprintf("%s|conf:%s", s, acc.ConfCommit.String())
	}
	return hashBytes([]byte(s))
}

// accountIsCanonical reports whether an account presented from OUTSIDE — in a
// state proof or a snapshot — has a shape consensus could have produced.
//
// It exists because stateLeaf joins its fields with '|' and ':' and no length
// prefixes. That is unambiguous for every account a chain can hold, since an
// asset id is always "tok" or "nft" plus 32 hex digits (AssetID,
// NonFungibleAssetID — holdings arise only from an issuance or from a mint
// that reproduces such an id). It is NOT unambiguous over arbitrary maps: the
// single "asset" `tokA:5|tokB` -> 7 writes the same leaf as tokA -> 5 and
// tokB -> 7, and `owner:X|expires` -> 100 the same leaf as a name record owned
// by X. A server could therefore hand a light client, or a node syncing from a
// snapshot, a different account behind a perfectly valid proof or state root.
//
// Holding the ids to their real shape closes that without touching the
// encoding (which is consensus): with ids that cannot contain a delimiter, the
// rest of the leaf parses one way only. Everything else about an account is
// left alone, so nothing a real chain holds is refused.
func accountIsCanonical(acc Account) error {
	for id := range acc.Assets {
		if !isCanonicalAssetID(id) {
			return fmt.Errorf("asset id %q is not one consensus derives", id)
		}
	}
	if n := len(acc.ConfCommit); n != 0 && n != 32 {
		return fmt.Errorf("confidential commitment is %d bytes, want 32", n)
	}
	return nil
}

// isCanonicalAssetID reports whether id has the form AssetID and
// NonFungibleAssetID emit: "tok" or "nft" followed by 32 lowercase hex digits.
func isCanonicalAssetID(id string) bool {
	if len(id) != 35 || (id[:3] != "tok" && id[:3] != "nft") {
		return false
	}
	for i := 3; i < len(id); i++ {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// stateRoot is the root of an authenticated TRIE over the account set (see
// trie.go), keyed by the hash of the address with stateLeaf as the committed
// value.
//
// It used to be a Merkle fold over the sorted accounts. That proved MEMBERSHIP
// and nothing else: a prover who omitted a leaf produced a tree a client could
// not distinguish from the truth, so "this address holds nothing" and "I am not
// showing you this address" looked identical. Absence is exactly what a client
// needs to reject a forged "you were never paid".
//
// In a trie the position of a key is fixed BY the key, so arriving at an empty
// slot — or at a different key's leaf — is itself the proof that the key is
// absent. That is the whole reason for the change, and it is a consensus change:
// the root differs from the fold's, so genesis and every block hash after it
// differ too.
//
// What this does NOT yet buy on its own is a disk-backed ledger. The trie
// commit is incremental (statetrie.go); the accounts are a StateDB, which is
// a map unless the node was opened with OpenDisk (diskstate.go).
func stateRoot(state StateDB) string {
	return stateTrieOf(state).Root()
}

// stateRootInto is stateRoot with the nodes the rebuild produces written
// through to cache rather than thrown away. It is the fallback path of the
// incremental committer (statetrie.go): a rebuild that repopulates the cache
// leaves the next block cheap again.
func stateRootInto(cache NodeStore, state StateDB) string {
	return stateTrieWarming(cache, state).Root()
}

// stateTrieWarming builds the state trie and warms cache with it.
//
// It does NOT build directly into the cache. A build reads back the
// intermediate nodes it has just written, and a bounded cache may have evicted
// them by then — so building into one can fail on a trie it is itself in the
// middle of constructing. The authoritative store for the build is therefore
// unbounded and private to it, and the cache only ever receives copies.
//
// And only copies of the FINISHED trie. Inserting the accounts one at a time
// rewrites each one's path, so a build writes roughly depth-many versions of
// the trie for every live node; every node used to be copied into the cache as
// it was written. Past ~18k accounts that is more than the default cache holds:
// the build's own discarded versions evicted the live trie it had just built,
// the next block missed and rebuilt again, and from then on EVERY block paid
// for a whole-ledger rebuild. Copying what the final root reaches is one pass
// over the live trie, and it leaves the cache holding exactly that.
func stateTrieWarming(cache NodeStore, state StateDB) *Trie {
	build := NewMemNodeStore()
	t := stateTrieInto(build, state)
	copyReachable(build, cache, t.Root())
	return NewTrie(&teeNodeStore{build: build, cache: cache}, t.Root())
}

// copyReachable writes every node reachable from root in src into dst. src is
// a complete store a trie was just built in, so a missing node there is a bug
// in the build, not a cache miss; it is skipped rather than panicking because
// dst is only a cache and an incomplete copy is merely slower later.
func copyReachable(src, dst NodeStore, root string) {
	stack := []string{root}
	for len(stack) > 0 {
		h := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if h == emptyNodeHash {
			continue
		}
		data, ok := src.GetNode(h)
		if !ok {
			continue
		}
		_ = dst.PutNode(h, data)
		n, err := decodeNode(data)
		if err != nil || n.leaf {
			continue
		}
		stack = append(stack, n.left, n.right)
	}
}

// teeNodeStore reads from an authoritative store first and writes to both. It
// is what lets a build warm a cache that may be evicting underneath it.
type teeNodeStore struct {
	build NodeStore
	cache NodeStore
}

func (t *teeNodeStore) GetNode(hash string) ([]byte, bool) {
	if data, ok := t.build.GetNode(hash); ok {
		return data, true
	}
	return t.cache.GetNode(hash)
}

func (t *teeNodeStore) PutNode(hash string, data []byte) error {
	if err := t.build.PutNode(hash, data); err != nil {
		return err
	}
	return t.cache.PutNode(hash, data)
}

// stateTrieOf builds the state trie for an account set in a throwaway store.
func stateTrieOf(state StateDB) *Trie {
	return stateTrieInto(NewMemNodeStore(), state)
}

// stateTrieInto builds the state trie for an account set into store.
// Deterministic: the trie is canonical, so insertion order cannot change the
// root (which is what stops two honest nodes committing different roots for
// identical state).
func stateTrieInto(store NodeStore, state StateDB) *Trie {
	// StateDB.Range yields in ascending address order, which is what makes the
	// root independent of how the ledger is stored. The map backing used to be
	// sorted here instead; moving the guarantee into the interface means a
	// future backend cannot reintroduce an order-dependence into a state root.
	t := NewTrie(store, EmptyTrieRoot())
	state.Range(func(addr string, acc Account) bool {
		if _, err := t.Update(trieKeyFor(addr), stateLeaf(addr, acc)); err != nil {
			return false
		}
		return true
	})
	return t
}

// AccountProof is a light-client proof about an address, against the state root
// a block header commits to.
//
// It answers BOTH questions, which the old Merkle-fold proof could not:
//
//   - Found: the address holds exactly this balance/nonce/assets.
//   - !Found with a valid proof: the address holds NOTHING — and that is a
//     positive result, not a failure to prove. It is what lets a client reject
//     a claim that a payment never happened, instead of having to take the
//     prover's silence for an answer.
type AccountProof struct {
	Found      bool      `json:"found"`
	Address    string    `json:"address"`
	Account    Account   `json:"account"`
	BlockIndex uint64    `json:"block_index"`
	StateRoot  string    `json:"state_root"`
	Proof      TrieProof `json:"proof"`
}

// ProveAccount builds a proof for addr against the current tip's state root.
// The second return reports whether the address was found; a false there still
// comes with a verifiable proof, of absence.
func (bc *Blockchain) ProveAccount(addr string) (AccountProof, bool) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	tip := bc.blocks[len(bc.blocks)-1]
	acct, present := bc.state.Lookup(addr)

	// Prove against the retained trie at the tip's committed root: O(depth)
	// rather than a full rebuild of the ledger per request, which is what made
	// this unauthenticated endpoint the most expensive call on the node. A cache
	// miss falls back to the rebuild, which is the old cost and the old answer.
	proof, err := NewTrie(bc.nodes, tip.StateRoot).Prove(trieKeyFor(addr))
	if err != nil {
		proof, err = stateTrieWarming(bc.nodes, bc.state).Prove(trieKeyFor(addr))
	}
	if err != nil {
		// Same reasoning as stateTrieOf: unreachable short of a hash collision,
		// and there is nothing truthful to return.
		return AccountProof{Address: addr, BlockIndex: tip.Index, StateRoot: tip.StateRoot}, false
	}
	return AccountProof{
		Found:      present,
		Address:    addr,
		Account:    acct,
		BlockIndex: tip.Index,
		StateRoot:  tip.StateRoot,
		Proof:      proof,
	}, present
}

// VerifyAccountProof checks a proof against a state root a light client has
// taken from a proof-of-work-verified header.
//
// It returns (valid, present). A valid proof with present=false is a proof that
// the address holds nothing — check `valid` first, then read `present`; treating
// !present as failure throws away the capability.
//
// The address is re-derived into a trie key here rather than trusted from the
// proof, so a prover cannot answer about one address while claiming another.
// VerifyAccountProofFor is VerifyAccountProof for the address the caller ASKED
// about. VerifyAccountProof derives the trie key from p.Address, which the
// server supplies — so a valid proof of a different (say, richer) address
// verifies perfectly and was being printed as the balance of the one queried.
func VerifyAccountProofFor(addr string, p AccountProof, root string) (valid, present bool) {
	if p.Address != addr {
		return false, false
	}
	return VerifyAccountProof(p, root)
}

func VerifyAccountProof(p AccountProof, root string) (valid, present bool) {
	key := trieKeyFor(p.Address)
	if p.Proof.Key != hexKey(key) {
		return false, false
	}
	valid, present = VerifyTrieProof(p.Proof, root)
	if !valid {
		return false, false
	}
	// A "found" claim must carry the account it claims: the value in the proof
	// has to be the commitment to the very account the caller is being shown.
	if present {
		if p.Proof.Value != stateLeaf(p.Address, p.Account) {
			return false, false
		}
		// The leaf matching is not enough on its own: see accountIsCanonical.
		if accountIsCanonical(p.Account) != nil {
			return false, false
		}
		return true, true
	}
	// An absence proof must not smuggle an account alongside it.
	if p.Found {
		return false, false
	}
	return true, false
}

// hexKey renders a trie key the way TrieProof carries it.
func hexKey(k trieKey) string { return hex.EncodeToString(k[:]) }
