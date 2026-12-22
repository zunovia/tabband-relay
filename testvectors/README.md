# testvectors

Test values shared by the relay (Go, `studio-relay/`) and the Android app (`studio-app/`, written later).
Both sides read these same files, so a change in one place is caught on the other side.
The files are plain JSON in UTF-8.

## pin.json

| Field | Meaning |
|---|---|
| `version` | Format version, 1. |
| `description` | Free text. |
| `cert_pem` | A self-signed certificate (PEM, ECDSA P-256) made by the relay's `internal/certs`. |
| `pin` | The pin of that certificate: base64url (no `=`, 43 characters) of the SHA-256 of the certificate's SubjectPublicKeyInfo (DER). In Java/Kotlin this is `cert.getPublicKey().getEncoded()` (X.509 SubjectPublicKeyInfo). |
| `other_pin` | The pin of a different key. A client that expects `pin` must refuse a certificate whose pin is `other_pin`. |
| `san_ips` | IP addresses the certificate carries in its SAN. |

The Go test `internal/certs` recomputes `pin` from `cert_pem`. The app's test should do the same and also check that `other_pin` does not equal it.
To make a new file (only if the certificate format changes): `STUDIORELAY_WRITE_VECTORS=1 go test ./internal/certs -run TestWriteVectors`, then update the Android test in the same change.

## pairing_uris.json

The text inside the pairing QR code: `studiorelay://pair?v=1&h=<IPs>&p=<port>&c=<code>&f=<pin>&n=<name>`

| Part | Rule |
|---|---|
| scheme / host | exactly `studiorelay` and `pair`, nothing else in the URL (no user, fragment, extra path) |
| `v` | `1` |
| `h` | one to four IP addresses (IPv4 or IPv6, no host names, no zone), separated by `,`; IPv6 colons are written `%3A` |
| `p` | port, a plain decimal number 1 to 65535 |
| `c` | pairing code, 22 characters of `A-Z a-z 0-9 - _` (128 bits, base64url) |
| `f` | certificate pin, 43 characters of the same set |
| `n` | optional, the PC's name, percent-encoded UTF-8, at most 64 characters, no control characters |

Each key may appear once. Keys the parser does not know are ignored.

The file has two lists:

- `valid`: each item has `name`, `uri` and `expected` (`v`, `hosts`, `port`, `code`, `pin`, `name`). The parser must return exactly `expected`.
- `invalid`: each item has `uri` and `reason`. The parser must refuse every one.

The Go parser is `pairing.ParseURI` (`internal/pairing`). Spaces in `n` are written `%20` by the relay; readers must also accept `+`.

## relay_id.json

The identifier the relay announces over mDNS (DNS-SD, service `_studiorelay._tcp`), so the app can find the PC again after its IP address changes.

`relay_id` = the first 16 characters of base64url (no `=`) of `SHA-256(UTF-8("studiorelay-id:" + pin))`, where `pin` is the certificate pin (the `f` value of the pairing URI). The relay uses it as the DNS-SD instance name and as the TXT entry `id=<relay_id>` (the only other TXT entry is `v=1`). The app computes it from the pin it stored when it paired, and accepts only an advertisement with the same id. The id is only a hint; the app still checks the certificate pin in TLS before it sends anything.

`cases` has `name`, `pin` and `relay_id`. The Go test is `internal/mdns` (`TestRelayIDVectors`); the app's test should read the same file.
