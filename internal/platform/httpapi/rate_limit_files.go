package api

import (
	"net/http"
	"time"
)

// filePartLimit leaves room for 200 MiB of parts each second from one address.
const filePartLimit = 1500

// filesRoutePolicies are for each address, with room for a few people there. What one person may do is limited where
// it is done: see hostControl.allowRequest, fileTransfers.create and transferFlow.
var filesRoutePolicies = map[string]RateLimitPolicy{
	"POST /me/computers/{id}/requests":          {Limit: 3000, Window: time.Minute},
	"POST /me/files/transfers":                  {Limit: 1500, Window: time.Minute},
	"DELETE /me/files/transfers/{id}":           {Limit: 1500, Window: time.Minute},
	"PUT /me/files/transfers/{id}/parts/{part}": {Limit: filePartLimit, Window: time.Minute},
	"GET /me/files/transfers/{id}/parts/{part}": {Limit: filePartLimit, Window: time.Minute},
}

// isFilesRequest tells whether only filesRoutePolicies count a request. A large folder sends many, and they must
// neither use up the total for all requests nor get everyone at the address blocked.
func isFilesRequest(r *http.Request) bool {
	_, ok := filesRoutePolicies[r.Method+" "+NormalizeRateLimitPath(r.URL.Path)]
	return ok
}
