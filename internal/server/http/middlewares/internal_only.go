package middlewares

import (
	"net"
	"net/http"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
)

var privateNets = func() []*net.IPNet {
	cidrs := []string{
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"::1/128",
		"fc00::/7",
		"fe80::/10",
	}
	nets := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err == nil {
			nets = append(nets, n)
		}
	}
	return nets
}()

// internalRejectLog limits the WARN lines of refused internal-route callers.
var internalRejectLog = log.NewLimiter(time.Minute)

func isPrivateIP(ipStr string) bool {
	if ipStr == "" {
		return false
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	for _, n := range privateNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// InternalOnly aborts the request unless every IP we can see for the caller is
// in a private network. We check both gin's resolved ClientIP (which follows
// X-Forwarded-For) and the raw TCP RemoteAddr, so an external attacker can't
// pass by spoofing X-Forwarded-For unless they're already inside the private network.
//
// Mounted on /api/v2/internal/* — the public gateway has no route for this
// prefix, so the only way to reach it is via the internal load balancer from
// inside the private network. The IP check is defense in depth against a
// misconfigured firewall.
func InternalOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		client := c.ClientIP()
		remote, _, _ := net.SplitHostPort(c.Request.RemoteAddr)
		if !isPrivateIP(client) || !isPrivateIP(remote) {
			// Only the route template is logged, not the actual path (the path is the s3Key).
			// The IP addresses themselves are not logged, only which of the two checks failed.
			// At most one WARN per minute (the others at DEBUG), so that a scan cannot flood the log.
			internalRejectLog.Warnf("[InternalOnly] rejected non-private caller: clientPrivate=%v, remotePrivate=%v, route=%s",
				isPrivateIP(client), isPrivateIP(remote), RouteLabel(c))
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"code": 4030,
				"msg":  "forbidden",
				"data": nil,
			})
			return
		}
		c.Next()
	}
}
