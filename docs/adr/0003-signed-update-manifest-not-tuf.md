# Signed update manifest, not TUF

**Status:** accepted (2026-12-04)

The charter requires signed auto-update with rollback for desktop and server. TUF (spec 1.0.37, `go-tuf` v2) is the reference design, but it assumes a signed metadata repository, delegations, and threshold key holders; for a single publisher distributing from static GitHub releases it adds a second metadata system without a second custodian. Artemis instead signs one canonical JSON manifest with an offline-held Ed25519 key (minisign-compatible): it binds `version`, `channel`, `keyID`, and every artifact's OS/arch/kind/filename/size/SHA-256, and the public key is embedded in every binary. Clients verify the manifest before selecting an artifact, stream-verify the hash and size, check the OS code signature, refuse a version lower than the running one, and dual-sign a rotation release with the old and new key.

This covers the TUF threats that matter here — rollback (monotonic version), mix-and-match (hashes bound to one manifest), arbitrary installation (kind/OS/arch allowlist), endless data (size caps), and mirror compromise (signature). The gap is threshold key compromise: a stolen signing key can sign a malicious release until rotation ships. Key custody (offline encrypted backup, protected CI environment, no key on developer machines) and visible release notes are the compensating controls. Revisit TUF if the release process gains multiple publishers, a mirror fleet, or a delegated signing team.

Consequences: no delegated signatures; losing every copy of the key requires an out-of-band trust-root update; the manifest and verification code are part of the public protocol and must stay backward-compatible across `keyID` changes.
