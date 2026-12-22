package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/apito-io/go-apito-plugin-sdk"
)

const (
	deliveryTimeout = 10 * time.Second
	userAgent       = "Apito-Webhooks/1"
)

// URLCheck is what an endpoint URL may point at. Both default to false: https only, and no
// private, loopback or link-local addresses (the engine's own network).
type URLCheck struct {
	AllowHTTP    bool
	AllowPrivate bool
}

// Sign returns the X-Apito-Signature value for body: "sha256=" + hex HMAC-SHA256(secret, body).
func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Deliverer posts events to endpoints.
type Deliverer struct {
	client *http.Client
	check  URLCheck

	mu   sync.Mutex
	sent map[string]time.Time // endpointID|eventID → when it was accepted
}

// NewDeliverer builds an HTTP client that refuses blocked addresses at connect time, so a DNS
// name cannot be pointed at an internal address after the URL was saved.
func NewDeliverer(check URLCheck) *Deliverer {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if !check.AllowPrivate && blockedIP(ip.IP) {
					return nil, fmt.Errorf("%s points at a private or local address", host)
				}
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("%s has no address", host)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: deliveryTimeout,
		MaxIdleConnsPerHost:   2,
	}
	return &Deliverer{
		client: &http.Client{
			Timeout:   deliveryTimeout,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse // a redirect is not a delivery
			},
		},
		check: check,
		sent:  map[string]time.Time{},
	}
}

func blockedIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() ||
		// 100.64.0.0/10 carrier-grade NAT, used by some cloud metadata and VPN ranges.
		(ip.To4() != nil && ip.To4()[0] == 100 && ip.To4()[1]&0xc0 == 64)
}

// body is the JSON sent to receivers: the event envelope as the engine sent it.
func eventBody(evt sdk.Event) ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		"id":              evt.ID,
		"type":            evt.Type,
		"version":         evt.Version,
		"occurred_at":     evt.OccurredAt,
		"organization_id": evt.OrganizationID,
		"project_id":      evt.ProjectID,
		"tenant_id":       evt.TenantID,
		"actor":           evt.Actor,
		"idempotency_key": evt.IdempotencyKey,
		"data":            evt.Data,
	})
}

// Post sends one event to one endpoint and returns the HTTP status. Any status outside 2xx is an error.
func (d *Deliverer) Post(ctx context.Context, ep Endpoint, evt sdk.Event) (int, error) {
	body, err := eventBody(evt)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-Apito-Event-Id", evt.ID)
	req.Header.Set("X-Apito-Event-Type", evt.Type)
	req.Header.Set("X-Apito-Delivery-Attempt", strconv.Itoa(evt.Attempt))
	req.Header.Set("X-Apito-Signature", Sign(ep.Secret, body))
	resp, err := d.client.Do(req)
	if err != nil {
		return 0, cleanErr(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("the receiver answered HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

func cleanErr(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) && ue.Unwrap() != nil {
		msg := ue.Unwrap().Error()
		if strings.Contains(msg, "context deadline exceeded") {
			return errors.New("the receiver did not answer within 10 seconds")
		}
		return errors.New(msg)
	}
	return err
}

// alreadySent reports whether this endpoint accepted this event before (a retry of an event
// another endpoint failed). Entries are kept for 12 hours, longer than the engine's retries.
func (d *Deliverer) alreadySent(endpointID, eventID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.sent[endpointID+"|"+eventID]
	return ok
}

func (d *Deliverer) markSent(endpointID, eventID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	d.sent[endpointID+"|"+eventID] = now
	if len(d.sent) > 5000 {
		for k, at := range d.sent {
			if now.Sub(at) > 12*time.Hour {
				delete(d.sent, k)
			}
		}
	}
}

// Dispatch sends an event to every active endpoint of its project that takes it. Endpoints that
// accepted it on an earlier try are skipped. If any endpoint fails, the error asks the engine
// to retry later.
func (d *Deliverer) Dispatch(ctx context.Context, store *Store, evt sdk.Event) error {
	if evt.ProjectID == "" {
		return nil
	}
	var failed []string
	for _, ep := range store.List(evt.ProjectID) {
		if !ep.Wants(evt.Type) || d.alreadySent(ep.ID, evt.ID) {
			continue
		}
		status, err := d.Post(ctx, ep, evt)
		store.Record(evt.ProjectID, ep.ID, evt.ID, status, err)
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", ep.URL, err))
			continue
		}
		d.markSent(ep.ID, evt.ID)
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}
