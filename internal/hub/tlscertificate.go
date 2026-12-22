package hub

import (
	"context"
	"crypto/tls"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"elohim/internal/hub/hubkeys"
)

// certificateSchedule is when the hub checks the age of its TLS certificate:
// at the start and then every interval, by the clock now. Run checks daily;
// tests pass their own to run, instead of waiting for days.
type certificateSchedule struct {
	interval time.Duration
	now      func() time.Time
}

func dailyCertificateSchedule() certificateSchedule {
	return certificateSchedule{interval: 24 * time.Hour, now: time.Now}
}

// servedCertificate is the TLS certificate that the hub serves with, which
// checkUntilDone exchanges while the hub runs. It's safe for concurrent use.
type servedCertificate struct {
	store *hubkeys.TLSCertificateStore

	mutex              sync.RWMutex // guards currentCertificate
	currentCertificate *hubkeys.TLSCertificate
}

// inUse returns the certificate that a new connection gets now.
func (certificate *servedCertificate) inUse() *hubkeys.TLSCertificate {
	certificate.mutex.RLock()
	defer certificate.mutex.RUnlock()
	return certificate.currentCertificate
}

// forHandshake is the server's tls.Config.GetCertificate. Every client gets
// the same certificate, whatever name it asked for.
func (certificate *servedCertificate) forHandshake(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	certificateInUse := certificate.inUse()
	return &tls.Certificate{
		Certificate: [][]byte{certificateInUse.Certificate.Raw}, PrivateKey: certificateInUse.Signer, Leaf: certificateInUse.Certificate,
	}, nil
}

// checkUntilDone replaces the certificate when its age calls for it, checking
// every interval until ctx is cancelled. The first check is an interval away:
// the certificate's store did the start's when it loaded it. Connections that
// are open keep what they have. hubURL, the address to open, is logged with
// each new certificate, for comparing its fingerprint in a browser.
func (certificate *servedCertificate) checkUntilDone(ctx context.Context, interval time.Duration, hubURL string) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			certificate.replaceIfDue(ctx, hubURL)
		}
	}
}

// replaceIfDue is one check of checkUntilDone. A replacement that fails is
// logged and leaves the old certificate in use, even one that has run out.
func (certificate *servedCertificate) replaceIfDue(ctx context.Context, hubURL string) {
	if _, isDue := certificate.inUse().ReplacementDue(certificate.store.Now()); !isDue {
		return
	}
	replacement, renewError := certificate.store.Renew(ctx)
	if renewError != nil {
		// One cut short by the shutdown isn't a failure.
		if ctx.Err() == nil {
			certificate.store.Logger.Error("couldn't replace the TLS certificate; going on with the old one until the next check", "error", renewError)
		}
		return
	}
	certificate.mutex.Lock()
	certificate.currentCertificate = replacement
	certificate.mutex.Unlock()
	certificate.store.Logger.Info("new connections get another TLS certificate",
		"certificate_fingerprint", replacement.Fingerprint(), "url", hubURL)
}

// startCertificateChecks runs checkUntilDone in the background and returns
// the function that stops it and waits for it to end.
func startCertificateChecks(ctx context.Context, certificate *servedCertificate, interval time.Duration, hubURL string) func() {
	checksContext, cancelChecks := context.WithCancel(ctx)
	checksEnded := make(chan struct{})
	go func() {
		defer close(checksEnded)
		certificate.checkUntilDone(checksContext, interval, hubURL)
	}()
	return func() {
		cancelChecks()
		<-checksEnded
	}
}

// addressToOpen returns the URL at which a browser reaches a hub that listens
// on boundAddress. On every interface that's the machine's host name, which
// is all the hub knows of: in a container it can't see the machine's
// addresses.
func addressToOpen(boundAddress *net.TCPAddr, hostName func() (string, error)) string {
	host := boundAddress.IP.String()
	if boundAddress.Zone != "" {
		host = host + "%" + boundAddress.Zone
	}
	if boundAddress.IP.IsUnspecified() {
		name, hostNameError := hostName()
		if hostNameError != nil || name == "" {
			// It still works on the hub's own machine.
			name = "localhost"
		}
		host = name
	}
	// HTTPS's own port is left out, as browsers do.
	authority := strings.TrimSuffix(net.JoinHostPort(host, strconv.Itoa(boundAddress.Port)), ":443")
	return (&url.URL{Scheme: "https", Host: authority}).String()
}
