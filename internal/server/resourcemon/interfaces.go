package resourcemon

// InterfaceCategoryStats is the server-side request accounting for one client
// interface category (M9-06): the Tempest shell, the browser capnp websocket,
// reverse-proxied grain app UIs, or everything else. Active is the number of
// requests currently inside the handler.
type InterfaceCategoryStats struct {
	Interface     string `json:"interface"`
	Requests      uint64 `json:"requests"`
	Active        int64  `json:"active"`
	RequestBytes  uint64 `json:"requestBytes"`
	ResponseBytes uint64 `json:"responseBytes"`
}

// InterfaceCounterStats is the same counter set without a name. It holds the
// overflow bucket for app-proxy requests whose grain id is beyond the bounded
// per-grain map.
type InterfaceCounterStats struct {
	Requests      uint64 `json:"requests"`
	Active        int64  `json:"active"`
	RequestBytes  uint64 `json:"requestBytes"`
	ResponseBytes uint64 `json:"responseBytes"`
}

// InterfaceGrainStats is the per-grain app-proxy counter set. GrainID is the
// 22-character base64url grain id.
type InterfaceGrainStats struct {
	GrainID       string `json:"grainID"`
	Requests      uint64 `json:"requests"`
	Active        int64  `json:"active"`
	RequestBytes  uint64 `json:"requestBytes"`
	ResponseBytes uint64 `json:"responseBytes"`
}

// InterfaceCapnpStats counts the browser capnp websocket connections and the
// capnp messages/bytes the server has exchanged over them. Connection frames
// are added to the cumulative totals when a connection closes.
type InterfaceCapnpStats struct {
	ConnectionsOpen int64  `json:"connectionsOpen"`
	InMessages      uint64 `json:"inMessages"`
	OutMessages     uint64 `json:"outMessages"`
	InBytes         uint64 `json:"inBytes"`
	OutBytes        uint64 `json:"outBytes"`
}

// InterfaceStats is the in-memory, server-side cost of serving each client
// interface side (M9-06). It measures the server process's request counts and
// bytes, not browser-side memory. Categories is always the four categories in
// fixed order (shell, capnp-api, app-proxy, other); Grains is sorted by grain
// id.
type InterfaceStats struct {
	Categories         []InterfaceCategoryStats `json:"categories"`
	Grains             []InterfaceGrainStats    `json:"grains"`
	GrainProxyOverflow InterfaceCounterStats    `json:"grainProxyOverflow"`
	Capnp              InterfaceCapnpStats      `json:"capnp"`
}
