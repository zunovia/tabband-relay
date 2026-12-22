// Package mdns advertises the relay on the local network with DNS-SD over
// multicast DNS (RFC 6762, RFC 6763), so the phone app can find this computer
// again after its IP address changes.
//
// The advertisement is only a hint ("try this address"). It carries no secret:
// the service instance name and the TXT record "id" are the relay_id, and the
// only other TXT record is "v=1". The phone still checks the certificate pin
// before it sends anything.
package mdns

import (
	"crypto/sha256"
	"encoding/base64"
)

// idPrefix is put in front of the pin before hashing, so the id cannot be
// mistaken for (or used as) any other hash of the pin.
const idPrefix = "studiorelay-id:"

// IDLength is the number of characters of the relay_id.
const IDLength = 16

// RelayID is the identifier the relay announces and the phone looks for:
// the first 16 characters of base64url(SHA-256("studiorelay-id:" + pin)).
//
// pin is the certificate pin as shown in the pairing URI (the "f" value). Anyone
// who can reach the relay can compute the id from the certificate, so it is an
// identifier, not a credential. (It is not config.Store.RelayID, which only names
// the settings folder.)
func RelayID(pin string) string {
	sum := sha256.Sum256([]byte(idPrefix + pin))
	return base64.RawURLEncoding.EncodeToString(sum[:])[:IDLength]
}
