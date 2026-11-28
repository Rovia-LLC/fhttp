# fhttp

<!-- This note is not necessary on this repo, but I won't delete it as it should be included on the original one.
**NOTE**
This maintenance of this library has moved over to [Carcraftz](https://github.com/bogdanfinn/fhttp). The only use for this repository is so imports will not break.

The "f" stands for "fly" *(or "flex")*. fhttp is a fork of `net/http` that provides an array of features pertaining to the fingerprint of the golang `http` client. Through these changes, the `http` client becomes much more flexible, and when combined with transports such as [uTLS](https://github.com/refraction-networking/utls) it can mitigate fingerprinting requests, reducing the chances that a server detects they were made by a golang program, instead having them appear to originate from a regular Chrome browser.

Documentation can be contributed, otherwise, look at tests and examples. The main one should be [example_client_test.go](example_client_test.go).
-->

## Features

### Ordered Headers

The package allows for both pseudo header order and normal header order. Most of the code is taken from [this Pull Request](https://go-review.googlesource.com/c/go/+/105755/).

**Note on HTTP/1.1 header order**
Although the header key is capitalized, the header order slice must be in lowercase.

```go
	req.Header = http.Header{
		"X-NewRelic-ID":         {"12345"},
		"x-api-key":             {"ABCDE12345"},
		"MESH-Commerce-Channel": {"android-app-phone"},
		"mesh-version":          {"cart=4"},
		"X-Request-Auth":        {"hawkHeader"},
		"X-acf-sensor-data":     {"3456"},
		"Content-Type":          {"application/json; charset=UTF-8"},
		"Accept":                {"application/json"},
		"Transfer-Encoding":     {"chunked"},
		"Host":                  {"example.com"},
		"Connection":            {"Keep-Alive"},
		"Accept-Encoding":       {"gzip"},
		HeaderOrderKey: {
			"x-newrelic-id",
			"x-api-key",
			"mesh-commerce-channel",
			"mesh-version",
			"user-agent",
			"x-request-auth",
			"x-acf-sensor-data",
			"transfer-encoding",
			"content-type",
			"accept",
			"host",
			"connection",
			"accept-encoding",
		},
		PHeaderOrderKey: {
			":method",
			":path",
			":authority",
			":scheme",
		},
	}
```

### Connection settings

fhhtp has Chrome-like connection settings, as shown below:

```text
SETTINGS_HEADER_TABLE_SIZE = 65536 (2^16)
SETTINGS_ENABLE_PUSH = 1
SETTINGS_MAX_CONCURRENT_STREAMS = 1000
SETTINGS_INITIAL_WINDOW_SIZE = 6291456
SETTINGS_MAX_FRAME_SIZE = 16384 (2^14)
SETTINGS_MAX_HEADER_LIST_SIZE = 262144 (2^18)
```

The default net/http settings, on the other hand, are the following:

```text
SETTINGS_HEADER_TABLE_SIZE = 4096
SETTINGS_ENABLE_PUSH = 0
SETTINGS_MAX_CONCURRENT_STREAMS = unlimited
SETTINGS_INITIAL_WINDOW_SIZE = 4194304
SETTINGS_MAX_FRAME_SIZE = 16384
SETTINGS_MAX_HEADER_LIST_SIZE = 10485760
```

The ENABLE_PUSH implementation was merged from [this Pull Request](https://go-review.googlesource.com/c/net/+/181497/).

### Request receive window

`Request.HTTP2StreamWindow` optionally raises one HTTP/2 stream's receive window
after its opening HEADERS. Zero retains the transport's advertised window;
nonzero values must be between that window and `2^31-1`. Connection settings,
other streams and HTTP/1 requests are unchanged. The transport sends the extra
credit before request DATA and uses the same target when replenishing consumed
response bytes; trailers do not repeat the initial update.

For example, the measured Firefox 159 profile advertises 131,072 bytes in
SETTINGS and raises each requested stream to 12,582,912 bytes, sending an initial
WINDOW_UPDATE of 12,451,840. A caller must opt in explicitly; this library does
not infer the target from User-Agent or claim that matching it prevents refusals.

`Request.UseFirefoxFlowControl` additionally selects the measured receive-credit
policy: replenish the connection on DATA receipt after 4 MiB, or when its remaining
window reaches 96 KiB. The target includes the initial 65,535 bytes. Replenish a
stream only for consumed bytes, at the same thresholds, excluding unread buffers
and streams that have ended or reset. Padding and late DATA on cancelled streams
still count against connection credit; closing a response does not refund it twice.

All requests sharing a connection must select the same policy; mixing enabled
and disabled requests is rejected before opening a stream. Zero keeps the default
policy. This option does not change the initial settings or grant and has no effect
on HTTP/1. Actual stream update sizes also depend on reader timing and backpressure;
matching thresholds does not imply byte-identical update timing.

### gzip, deflate, and br encoding

`gzip`, `deflate`, and `br` encoding are all supported by the package.

### Pseudo header order

fhttp supports pseudo header order for http2, helping mitigate fingerprinting. You can read more about how it works [here](https://www.akamai.com/uk/en/multimedia/documents/white-paper/passive-fingerprinting-of-http2-clients-white-paper.pdf).

### Backward compatible with net/http

Although this library is an extension of `net/http`, it is also meant to be backward compatible. Replacing

```go
import (
   "net/http"
)
```

with

```go
import (
    http "github.com/bogdanfinn/fhttp"
)
```

SHOULD not break anything.

## Credits

Special thanks to the following people for helping me with this project.

- [cc](https://github.com/x04/) for guiding me when I first started this project and inspiring me with [cclient](https://github.com/x04/cclient)

- [umasi](https://github.com/umasii) for being good rubber ducky and giving me tips for http2 headers
