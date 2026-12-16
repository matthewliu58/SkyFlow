package util

// Request headers consumed or forwarded by data-proxy. Keep all wire names here
// so they stay aligned with client-plugin and control-plane.
const (
	HeaderPre      = "X-Pre"
	HeaderHops     = "X-Hops"
	HeaderIndex    = "X-Index"
	HeaderDestType = "X-Dest-Type"
)

// RemoteDisk is the X-Dest-Type value for uploads whose last hop targets a
// remote disk node (the final hop keeps the original method instead of PUT).
const RemoteDisk = "remote-disk"
