package spk

import (
	"io"

	pkgcapnp "zenhack.net/go/tempest/capnp/package"

	"capnproto.org/go/capnp/v3"
)

// AppIDs returns the public key / app id of every key in the keyring, in file
// order.
func (k Keyring) AppIDs() ([]AppID, error) {
	ret := make([]AppID, 0, len(k.keys))
	for _, keyFile := range k.keys {
		pubKey, err := keyFile.PublicKey()
		if err != nil {
			return nil, ErrMalformedKey
		}
		var id AppID
		if err := (&id).UnmarshalBinary(pubKey); err != nil {
			return nil, err
		}
		ret = append(ret, id)
	}
	return ret, nil
}

// WriteMessage writes the key as a standalone Cap'n Proto KeyFile message.
// This is the binary format printed by `spk getkey` and accepted by keyring
// concatenation.
func (k Key) WriteMessage(w io.Writer) error {
	msg, _, err := capnp.NewMessage(capnp.SingleSegment(nil))
	if err != nil {
		return err
	}
	if err := msg.SetRoot(pkgcapnp.KeyFile(k).ToPtr()); err != nil {
		return err
	}
	return capnp.NewEncoder(w).Encode(msg)
}
