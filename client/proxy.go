package client

import (
	"01proxy/model"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

// ProxyHandler requires HTTP proxy authentication (Proxy-Authorization: Basic)
// on every CONNECT request. Credentials come from the TCPRP_AUTH env var
// in "user:password" form.
type ProxyHandler struct {
	credHash [32]byte
}

func (h *ProxyHandler) authorized(r *http.Request) bool {
	user, pass, ok := parseProxyBasicAuth(r.Header.Get("Proxy-Authorization"))
	if !ok {
		return false
	}
	got := sha256.Sum256([]byte(user + ":" + pass))
	return subtle.ConstantTimeCompare(got[:], h.credHash[:]) == 1
}

func (h *ProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Only handle CONNECT method for HTTPS tunneling
	if r.Method != http.MethodConnect {
		http.Error(w, "Only HTTPS (CONNECT) is supported", http.StatusMethodNotAllowed)
		log.Printf("Rejected non-CONNECT request: %s %s", r.Method, r.URL)
		return
	}

	if !h.authorized(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="tcprp"`)
		http.Error(w, "Proxy authentication required", http.StatusProxyAuthRequired)
		log.Printf("Rejected unauthenticated CONNECT from %s", r.RemoteAddr)
		return
	}

	log.Printf("CONNECT request: %s", r.Host)

	// Dial the target server
	targetConn, err := net.DialTimeout("tcp", r.Host, 10*time.Second)
	if err != nil {
		http.Error(w, "Failed to connect to target", http.StatusServiceUnavailable)
		log.Printf("Failed to connect to %s: %v", r.Host, err)
		return
	}
	defer targetConn.Close()

	// Hijack the connection
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "Hijacking not supported", http.StatusInternalServerError)
		log.Println("Hijacking not supported")
		return
	}

	clientConn, _, err := hijacker.Hijack()
	if err != nil {
		http.Error(w, "Failed to hijack connection", http.StatusInternalServerError)
		log.Printf("Failed to hijack: %v", err)
		return
	}
	defer clientConn.Close()

	// Send 200 Connection Established
	_, err = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	if err != nil {
		log.Printf("Failed to write response: %v", err)
		return
	}

	// Bidirectional copy
	model.BiCopy(targetConn, clientConn)

	log.Printf("Connection closed: %s", r.Host)
}

func Proxy() *net.TCPAddr {
	creds := os.Getenv("TCPRP_AUTH")
	if creds == "" {
		log.Fatal("TCPRP_AUTH must be set to user:password; refusing to run an open proxy")
	}
	proxy := &ProxyHandler{credHash: sha256.Sum256([]byte(creds))}
	server := &http.Server{
		Addr:         ":0",
		Handler:      proxy,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}

	log.Println("This proxy only supports HTTPS (CONNECT method)")
	ln, tcpAddr, err := model.ServerListen(server)
	if err != nil {
		log.Fatal(err)
		return nil
	}

	go func() {
		err = server.Serve(ln)
		if err != nil {
			log.Fatal(err)
			return
		}
	}()
	log.Println("Starting HTTPS proxy on :", tcpAddr)

	return tcpAddr
}
