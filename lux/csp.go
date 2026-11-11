package lux

// cspNonceVar is the c.Var key c.CSPNonce keeps the request's nonce under, so every copy of c
// (AsSystem, AsUser, Tx) and every template hands out the same one.
const cspNonceVar = "csp_nonce"

// CSPNonce is the request's Content-Security-Policy nonce: random, made on first use, the same
// for the rest of the request. The app's policy lists it as script-src 'nonce-<value>'; inline
// scripts carry it through the :javascript HAML filter and the cspNonce template func.
func (c *Ctx) CSPNonce() string {
	if n, ok := c.Var[cspNonceVar].(string); ok {
		return n
	}
	n := randomToken()
	c.Var[cspNonceVar] = n
	return n
}

// cspNonce is the "cspNonce" template func: <script nonce="{{cspNonce $}}"> in a page, layout or
// partial given $.
func cspNonce(data any) (string, error) {
	c, err := PageCtx(data, "cspNonce")
	if err != nil {
		return "", err
	}
	return c.CSPNonce(), nil
}
