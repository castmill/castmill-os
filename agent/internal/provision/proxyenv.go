package provision

import (
	"bufio"
	"strings"

	"github.com/castmill/castmill-os/agent/internal/config"
)

// RunProxyEnv is the environment file of the agent, the players and RAUC
// (EnvironmentFile=). castmill-agent proxy-env writes it from ProxyEnv.
const RunProxyEnv = "/run/castmill-proxy.env"

// RAUCProxyEnv is the copy of RunProxyEnv that RAUC loaded when it last
// started (ExecStartPre of rauc.service). The agent compares the two before
// an installation instead of comparing times, which a clock change upsets.
const RAUCProxyEnv = "/run/castmill-rauc-proxy.env"

// SafeProxyEnv returns the proxy settings of a proxy.env file that may be
// given to a process: only the proxy variables, only with values a proxy
// address or a no_proxy list can have, and CASTMILL_PROXY_CA only when it
// names caPath. RAUC runs as root, so a line like LD_PRELOAD=... in the file
// must never reach it, whatever wrote the file.
func SafeProxyEnv(content, caPath string) string {
	order := []string{"http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "no_proxy", "NO_PROXY", "CASTMILL_PROXY_CA"}
	vals := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		switch k {
		case "http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY":
			ok = config.ValidProxyURL(v)
		case "no_proxy", "NO_PROXY":
			ok = config.ValidNoProxy(v)
		case "CASTMILL_PROXY_CA":
			ok = caPath != "" && v == caPath
		default:
			ok = false
		}
		if ok {
			vals[k] = v
		}
	}
	var b strings.Builder
	for _, k := range order {
		if v, ok := vals[k]; ok {
			b.WriteString(k + "=" + v + "\n")
		}
	}
	return b.String()
}
