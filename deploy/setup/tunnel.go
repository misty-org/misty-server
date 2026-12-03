package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const billingService = "http://billing:8091"

func apiService(port string) string { return "http://api:" + port }

type tunnel struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ConfigSrc string `json:"config_src"`
	DeletedAt string `json:"deleted_at"`
}

type dnsRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
}

type zone struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Account struct {
		ID string `json:"id"`
	} `json:"account"`
}

func resolveZone(ctx context.Context, cf *cloudflare, inputs *Inputs) (zone, error) {
	var found zone
	labels := strings.Split(inputs.Hostname, ".")
	for start := 0; start+1 < len(labels) && found.ID == ""; start++ {
		name := strings.Join(labels[start:], ".")
		var zones []zone
		if err := cf.call(ctx, "GET", "zones?"+url.Values{"name": {name}}.Encode(), nil, &zones); err != nil {
			return zone{}, err
		}
		var matches []zone
		for _, candidate := range zones {
			if candidate.Name == name && candidate.ID != "" {
				matches = append(matches, candidate)
			}
		}
		if len(matches) > 1 {
			return zone{}, fmt.Errorf("%d Cloudflare accounts the API token can see have the zone %s; give the token access to only the account that holds MISTY_HOSTNAME", len(matches), name)
		}
		if len(matches) == 1 {
			found = matches[0]
		}
	}
	if found.ID == "" {
		return zone{}, fmt.Errorf("the Cloudflare API token can see no zone that holds MISTY_HOSTNAME %s; give it Zone Read on that zone", inputs.Hostname)
	}
	if found.Account.ID == "" {
		return zone{}, fmt.Errorf("Cloudflare returned the zone %s without its account", found.Name)
	}
	if !inZone(inputs.Hostname, found.Name) {
		return zone{}, fmt.Errorf("MISTY_HOSTNAME %s is not in the zone %s", inputs.Hostname, found.Name)
	}
	inputs.ZoneID, inputs.AccountID = found.ID, found.Account.ID
	cf.account = found.Account.ID
	return found, nil
}

func provisionTunnel(ctx context.Context, cf *cloudflare, inputs Inputs, names Names, store *Store) error {
	query := url.Values{"name": {names.Tunnel}, "is_deleted": {"false"}}
	var tunnels []tunnel
	if err := cf.call(ctx, "GET", cf.accountPath("cfd_tunnel?%s", query.Encode()), nil, &tunnels); err != nil {
		return err
	}
	var matches []tunnel
	for _, item := range tunnels {
		if item.Name == names.Tunnel && item.DeletedAt == "" {
			matches = append(matches, item)
		}
	}
	if len(matches) > 1 {
		return fmt.Errorf("Cloudflare has %d tunnels named %s; delete the extra ones", len(matches), names.Tunnel)
	}
	var current tunnel
	if len(matches) == 1 {
		current = matches[0]
		if current.ConfigSrc == "local" {
			return fmt.Errorf("the tunnel %s is managed locally; delete it or let Misty manage it", names.Tunnel)
		}
	} else {
		body := map[string]any{"name": names.Tunnel, "config_src": "cloudflare"}
		if err := cf.call(ctx, "POST", cf.accountPath("cfd_tunnel"), body, &current); err != nil {
			return err
		}
	}
	if current.ID == "" {
		return errors.New("Cloudflare returned a tunnel without an ID")
	}

	hostnames := []string{inputs.Hostname}
	ingress := []map[string]any{{"hostname": inputs.Hostname, "service": apiService(inputs.Port)}}
	if inputs.BillingHostname != "" {
		hostnames = append(hostnames, inputs.BillingHostname)
		ingress = append(ingress, map[string]any{"hostname": inputs.BillingHostname, "service": billingService})
	}
	ingress = append(ingress, map[string]any{"service": "http_status:404"})
	config := map[string]any{"config": map[string]any{"ingress": ingress}}
	if err := cf.call(ctx, "PUT", cf.accountPath("cfd_tunnel/%s/configurations", current.ID), config, nil); err != nil {
		return err
	}
	for _, hostname := range hostnames {
		if err := ensureDNS(ctx, cf, inputs.ZoneID, hostname, current.ID); err != nil {
			return err
		}
	}
	var token string
	if err := cf.call(ctx, "GET", cf.accountPath("cfd_tunnel/%s/token", current.ID), nil, &token); err != nil {
		return err
	}
	if token == "" {
		return errors.New("Cloudflare returned an empty tunnel token")
	}
	store.State[tunnelState] = current.ID
	store.Set("CLOUDFLARE_TUNNEL_TOKEN", token)
	return nil
}

func ensureDNS(ctx context.Context, cf *cloudflare, zoneID, hostname, tunnelID string) error {
	target := tunnelID + ".cfargotunnel.com"
	var records []dnsRecord
	query := url.Values{"name": {hostname}}
	if err := cf.call(ctx, "GET", "zones/"+zoneID+"/dns_records?"+query.Encode(), nil, &records); err != nil {
		return err
	}
	switch {
	case len(records) == 0:
		body := map[string]any{"type": "CNAME", "name": hostname, "content": target, "proxied": true, "comment": "Misty tunnel"}
		return cf.call(ctx, "POST", "zones/"+zoneID+"/dns_records", body, nil)
	case len(records) > 1:
		return fmt.Errorf("%s has %d DNS records; keep none or only the tunnel's CNAME", hostname, len(records))
	}
	record := records[0]
	if record.Type != "CNAME" || record.Content != target {
		return fmt.Errorf("%s already has a %s record for something else; remove it so Misty can route the hostname to its tunnel", hostname, record.Type)
	}
	if !record.Proxied {
		return cf.call(ctx, "PATCH", "zones/"+zoneID+"/dns_records/"+record.ID, map[string]any{"proxied": true}, nil)
	}
	return nil
}

func inZone(host, zone string) bool {
	return host == zone || hasSuffix(host, "."+zone)
}

func hasSuffix(value, suffix string) bool {
	return len(value) > len(suffix) && value[len(value)-len(suffix):] == suffix
}
