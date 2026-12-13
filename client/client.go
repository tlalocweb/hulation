package client

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tlalocweb/hulation/handler"
	"github.com/tlalocweb/hulation/utils"
)

type Client struct {
	apiUrl     string
	token      string
	Noisy      bool // set to true to print output to OutputFunc
	NoisyErr   bool // set to true to error output to ErrOutFunc
	httpClient *http.Client
	managedTLS *tls.Config
	// url breakdown
	proto  string                            // protocol
	host   string                            // host
	port   int64                             // port
	path   string                            // path
	Output func(string, ...any) (int, error) // defaults to fmt.Printf
	ErrOut func(string, ...any) (int, error) // defaults to fmt.Printf

	// gRPC client state (populated by DialGRPC). Nil until the caller
	// opts into the gRPC path.
	grpc *grpcState
	// InsecureSkipTLSVerify: skip server-cert verification on gRPC
	// connections. Useful for self-signed certs in dev / test. Only
	// honored for a conventional client when set before DialGRPC.
	InsecureSkipTLSVerify bool
}

func (c *Client) out(format string, a ...any) {
	if c.Noisy {
		c.Output(format, a...)
	}
}

func (c *Client) errout(format string, a ...any) {
	if c.NoisyErr {
		c.ErrOut(format, a...)
	}
}

// NewClient creates a new client
// Url is mandatory, token is optional - if no token is provided
// then a call of Auth() will be needed
func NewClient(url string, token string) (c *Client) {
	c = &Client{
		apiUrl:     url,
		token:      token,
		Noisy:      false,
		NoisyErr:   false,
		httpClient: http.DefaultClient,
		Output:     fmt.Printf,
		ErrOut:     fmt.Printf,
	}
	c.proto, c.host, c.port, c.path = utils.GetURLPieces(url)
	return
}

// SetInsecure configures a conventional client to skip TLS certificate verification.
func (c *Client) SetInsecure(insecure bool) {
	if c.managedTLS != nil {
		return
	}
	if insecure {
		c.httpClient = &http.Client{
			Transport: &http.Transport{
				TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
				ForceAttemptHTTP2: true,
			},
		}
	} else {
		c.httpClient = http.DefaultClient
	}
}

func (c *Client) GetAPIUrl() string {
	return c.apiUrl
}

func (c *Client) GetToken() string {
	return c.token
}

// SetToken installs a bearer token after construction. Used by
// flows that authenticate mid-run (e.g. OPAQUE rotation: the
// caller logs in to mint a fresh JWT, then attaches it to the
// register-init/finish requests).
func (c *Client) SetToken(token string) {
	c.token = token
}

func (c *Client) GetHTTPClient() *http.Client {
	return c.httpClient
}

type ClientError struct {
	StatusCode int
	Body       string
	RootCause  error
}

func (e *ClientError) Error() (ret string) {
	ret = "ClientError "
	if e.StatusCode > 0 {
		ret = fmt.Sprintf("%s: response %d", ret, e.StatusCode)
	}
	if e.RootCause != nil {
		ret = fmt.Sprintf("%s: %s", ret, e.RootCause.Error())
	}
	// Include the response body when the server gave us one. Without
	// this, callers that print err.Error() see only "response 400"
	// and lose the actual server-side reason.
	if e.Body != "" {
		ret = fmt.Sprintf("%s: %s", ret, strings.TrimSpace(e.Body))
	}
	return
}

type ClientResponse struct {
	StatusCode int
	Body       string
	Response   interface{}
	start      time.Time
	finish     time.Time
}

func NewResponse() (r *ClientResponse) {
	r = &ClientResponse{
		start: time.Now(),
	}
	return
}

func (r *ClientResponse) Finish(statuscode int, body string, response interface{}) {
	r.finish = time.Now()
	r.StatusCode = statuscode
	r.Body = body
	r.Response = response
}

func (r *ClientResponse) Duration() time.Duration {
	return r.finish.Sub(r.start)
}

type AuthResponse struct {
	Token          string `json:"jwt"`
	TotpRequired   bool   `json:"totp_required,omitempty"`
	TotpToken      string `json:"totp_token,omitempty"`
	TotpNeedsSetup bool   `json:"totp_needs_setup,omitempty"`
}

// Auth (legacy plaintext-over-TLS login) was removed. Hula now
// requires OPAQUE PAKE for every password-based login. Use
// (*Client).OpaqueLogin in client/opaque.go instead.

func (c *Client) StatusAuthOK() (resp *ClientResponse, err error) {
	url := c.apiUrl + "/api/auth/ok"
	c.out("GET statusauthok url: %s\n", url)
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		c.errout("Error creating request: %s\n", err.Error())
		err = &ClientError{RootCause: fmt.Errorf("error creating request: %s", err.Error())}
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp = NewResponse()
	res, err := c.httpClient.Do(req)
	if err != nil {
		c.errout("client: error making http request: %s\n", err)
		err = &ClientError{RootCause: fmt.Errorf("error making http request: %s", err.Error())}
		return
	}
	resp.Finish(res.StatusCode, "", nil)
	c.out("response: %d\n", res.StatusCode)
	resBody, err := io.ReadAll(res.Body)
	if err != nil {
		c.errout("client: could not read response body: %s\n", err)
		err = &ClientError{StatusCode: res.StatusCode, RootCause: fmt.Errorf("could not read response body (ReadAll): %s", err.Error())}
		return
	}
	c.out("body: %s\n", string(resBody))
	resp.Body = string(resBody)
	if res.StatusCode != 200 {
		c.errout("Error: %d  Body: %s\n", res.StatusCode, string(resBody))
		err = &ClientError{StatusCode: res.StatusCode, Body: string(resBody)}
		return
	}
	var respok handler.StatusAuthOKResp
	err = json.Unmarshal(resBody, &respok)
	if err != nil {
		c.errout("Error unmarshalling response: %s\n", err.Error())
		err = &ClientError{StatusCode: res.StatusCode, Body: string(resBody), RootCause: fmt.Errorf("error unmarshalling response: %s", err.Error())}
	} else {
		resp.Response = &respok
	}

	return
}
