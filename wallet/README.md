# wallet

Module `github.com/nexusriot/DNAS/wallet` — key management for DNAS.

- Ed25519 keypairs (`New`, `Load`, `Save`, `LoadOrCreate`).
- Address derivation: `dnas` + `hex(sha256(pubkey)[:20] ‖ checksum)`
  (`Address`, `AddressFromPubKey`, `AddressFromPubKeyHex`). `ValidateAddress`
  rejects mistyped addresses via the checksum.
- Signing and verification (`Sign`, `Verify`).
- Edwards25519 arithmetic, Pedersen commitments and 64-bit range proofs,
  stealth meta-addresses, and RFC 9591 FROST(Ed25519, SHA-512). A FROST
  signature verifies with the ordinary Ed25519 check.
- **Message** signing (`message.go`: `SignMessage`, `VerifyMessage`,
  `MessagePreimage`) — proving control of an address without spending from it.
  The preimage is a *domain-tagged*, length-committed hash, so a message
  signature can never be replayed as a transaction: a wallet that signed
  whatever bytes it was handed could be asked to "prove you own this address"
  with the serialization of a transfer. `VerifyMessage` returns the address a
  signature proves, which the caller must compare against the one it expected.
- Encryption at rest: `SaveEncrypted` / `LoadEncrypted` / `LoadOrCreateEncrypted`
  derive a key from a passphrase with PBKDF2-HMAC-SHA256 and seal the seed with
  AES-256-GCM. New files use `KDFIterations` (600,000 rounds, the OWASP figure
  for PBKDF2-SHA256; it was 200,000); the count is stored in the file, so older
  files still decrypt, and a count above 10M is refused rather than letting a
  crafted file burn minutes of CPU. `Load` recognizes an encrypted file opened
  without a passphrase and says so, rather than failing on a seed-length check.
  `IsEncryptedFile(path)` reports whether a file is encrypted and at how many
  rounds (the CLI uses it to decide whether to prompt), and
  `ParseKeyFile(data, pass)` opens either kind from bytes (`dnas backup verify`).
- Key hygiene: `Wallet.Wipe` / `HDWallet.Wipe` zero the private key (and seed)
  once a caller is done with it; the save/load paths zero their seed, plaintext
  and derived-key buffers. Best effort in a garbage-collected language — copies
  the runtime made are out of reach — but it shortens how long a key sits in
  memory and in a core dump.
- **Encrypted blobs** (`blob.go`: `SaveEncryptedBlob`, `LoadEncryptedBlob`) — the
  same KDF and cipher for something that is not one key: a backup bundle of key
  files, identities and watch lists (`dnas backup`). Written `0600` through a
  temp file and a rename, since an interrupted write must not leave a truncated
  backup where the previous good one was; it refuses an empty passphrase, and a
  malformed nonce is rejected rather than panicking inside GCM.
- **Bech32m spelling** (`bech32.go`: `ToBech32`, `FromBech32`, `IsBech32`,
  `NormalizeAddress`) — an interchange encoding of the same 20 bytes with a
  stronger typo-detecting checksum. Clients accept either spelling and normalize
  to the canonical `dnas`+hex one before signing; consensus sees only that one.
- BIP39 mnemonics (`bip39.go`, canonical embedded English wordlist) +
  HD derivation (`hd.go`: `NewHD`, `HDFromMnemonic`, `Derive(index)`) so one
  seed backs up many addresses. `Derive` is SLIP-0010 (`slip10.go`:
  `DeriveAccount`, `DerivePath`, `AccountPath`, hardened
  `m/44'/coin'/account'/0'/index'`); `DeriveLegacy` keeps the pre-SLIP-0010
  scheme reachable for mnemonics used before the change.
- Multisig (`MultisigAddress(threshold, pubkeys)`): the address of an M-of-N
  script, same format/checksum as a normal address.
- HTLC (`htlc.go`, `HTLCAddress(hashHex, recipientHex, senderHex, timeout)`): the
  address of a hash-time-locked contract — a deterministic hash of its script
  params, in the same format/checksum as normal and multisig addresses, so it is
  funded and validated like any other.
- Vault (`vault.go`, `VaultAddress(hotHex, coldHex, unlock)`): the address of a
  time-delayed vault, derived the same way. Its cold key spends at any height and
  its hot key only from `unlock` on, so a stolen hot key has to wait out the delay
  while the offline cold key rescues the coin. The two keys must differ — one key
  in both roles is just a slower single-key account.

Plaintext key files store only the 32-byte Ed25519 seed, `0600`. Whether a new
file is written encrypted is the caller's decision; the `dnas` CLI encrypts by
default. No dependencies
on other DNAS modules.
