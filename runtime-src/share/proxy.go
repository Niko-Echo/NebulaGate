package main

import (
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
)

const defaultGatewayPort = 47833

func gatewayProxy(port int) http.Handler {
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true

	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Header.Del("Upgrade")
			r.Out.Header.Del("Connection")
		},
		FlushInterval: -1,
		ModifyResponse: func(r *http.Response) error {
			if r.StatusCode == http.StatusSwitchingProtocols ||
				(r.StatusCode >= 300 && r.StatusCode < 400 && r.StatusCode != http.StatusNotModified) {
				return errors.New("unexpected gateway response")
			}
			return nil
		},
		ErrorLog: log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "Gateway unavailable", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Match the raw target; decoded paths and ServeMux cleaning admit aliases.
		if (r.Method == http.MethodGet && r.RequestURI == "/v1/models") ||
			(r.Method == http.MethodPost && r.RequestURI == "/v1/chat/completions") {
			proxy.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})
}
