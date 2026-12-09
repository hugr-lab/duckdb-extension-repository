package store

import (
	"fmt"
	"time"
)

// Ceilings are the most of each kind a tenant (or one of its objects) may hold, and the longest hold
// and publisher key lifetime: product limits an operator tunes in the configuration
// (limits.ceilings, spec 0038 as amended on 2026-10-31), never fixed in code. A tenant's own limits
// (spec 0038) are set at or below these. The bounds that keep one request or one remote answer small
// (page and body sizes) stay in code.
type Ceilings struct {
	Channels             int
	Upstreams            int
	PublisherKeys        int // per tenant, unexpired ones (spec 0053 phase 5a-3: a tenant's keys; every row, expired included, at most twice it)
	SigningKeys          int // non-retired keys per set: a channel's keys, a tenant's client keys
	Issuers              int
	Grants               int
	PackageGroups        int
	GroupMembers         int // per group
	TenantGroupMembers   int // per tenant, every group
	Blocks               int
	Attachments          int // per writing source (spec 0053 phase 5b-2)
	AttachmentHeads      int // per (source, type, name, body, kind, writer)
	UpstreamEntries      int // per upstream
	EntryVersions        int // per entry
	UpstreamKeys         int // per upstream
	UpstreamCells        int // one upstream's matrix
	TenantCells          int // every upstream of a tenant
	DiscoveredNames      int // a mirror's "*" (spec 0039)
	Credentials          int // a tenant's credentials (spec 0049)
	MaxHold              time.Duration
	PublisherKeyLifetime time.Duration
	IssuerTokenLifetime  time.Duration // the most an issuer's max_token_lifetime may be
	RetentionGrace       time.Duration // the longest grace a tenant or a channel's retention may set (spec 0042)
}

// DefaultCeilings are the ceilings a configuration that sets none has.
func DefaultCeilings() Ceilings {
	return Ceilings{
		Channels: 1000, Upstreams: 100, PublisherKeys: 100,
		SigningKeys: 16, Issuers: 16, Grants: 1000, PackageGroups: 100, GroupMembers: 1000,
		TenantGroupMembers: 10000, Blocks: 10000,
		Attachments: 100000, AttachmentHeads: 20, UpstreamEntries: 1000, EntryVersions: 100,
		UpstreamKeys: 10, UpstreamCells: 20000, TenantCells: 100000, DiscoveredNames: 1000, Credentials: 20,
		MaxHold: 90 * 24 * time.Hour, PublisherKeyLifetime: 366 * 24 * time.Hour, IssuerTokenLifetime: 7 * 24 * time.Hour,
		RetentionGrace: 90 * 24 * time.Hour,
	}
}

// MaxSigningKeys is the most non-retired keys a set may hold: a channel's keys, a tenant's client
// keys (spec 0049).
var MaxSigningKeys = 16

// MaxKeyLifetime is the furthest a publisher key's expiry may be.
var MaxKeyLifetime = 366 * 24 * time.Hour

// MaxIssuerTokenLifetime is the most an issuer's max_token_lifetime may be.
var MaxIssuerTokenLifetime = 7 * 24 * time.Hour

// Check refuses a ceiling below 1 (a duration: below a second).
func (c Ceilings) Check() error {
	for _, f := range c.counts() {
		if *f.v < 1 {
			return fmt.Errorf("%w: limits.ceilings.%s must be at least 1", ErrInvalid, f.name)
		}
	}
	if c.MaxHold < time.Second || c.PublisherKeyLifetime < time.Second || c.IssuerTokenLifetime < time.Minute || c.RetentionGrace < time.Second {
		return fmt.Errorf("%w: limits.ceilings: max_hold, publisher_key_lifetime and retention_grace are at least 1s, issuer_token_lifetime at least 1m", ErrInvalid)
	}
	return nil
}

func (c *Ceilings) counts() []struct {
	name string
	v    *int
} {
	return []struct {
		name string
		v    *int
	}{
		{"channels", &c.Channels}, {"upstreams", &c.Upstreams}, {"publisher_keys", &c.PublisherKeys},
		{"signing_keys", &c.SigningKeys}, {"issuers", &c.Issuers}, {"grants", &c.Grants},
		{"package_groups", &c.PackageGroups}, {"group_members", &c.GroupMembers},
		{"tenant_group_members", &c.TenantGroupMembers}, {"blocks", &c.Blocks}, {"attachments", &c.Attachments},
		{"attachment_heads", &c.AttachmentHeads}, {"upstream_entries", &c.UpstreamEntries},
		{"entry_versions", &c.EntryVersions}, {"upstream_keys", &c.UpstreamKeys},
		{"upstream_cells", &c.UpstreamCells}, {"tenant_cells", &c.TenantCells},
		{"discovered_names", &c.DiscoveredNames}, {"credentials", &c.Credentials},
	}
}

// SetCeilings puts c in force for this process: the server's configuration, set once as the store
// opens (tests set and restore it). It is not synchronised: never call it with different ceilings
// while requests run. Ceilings already in force are not written again, so opening several stores
// with one configuration (tests, replicas of a process) only reads them.
func SetCeilings(c Ceilings) {
	if c == CurrentCeilings() {
		return
	}
	MaxChannels, MaxUpstreams = c.Channels, c.Upstreams
	MaxPublisherKeys, MaxSigningKeys, MaxIssuers, MaxGrants = c.PublisherKeys, c.SigningKeys, c.Issuers, c.Grants
	MaxPackageGroups, MaxGroupMembers, MaxTenantMembers = c.PackageGroups, c.GroupMembers, c.TenantGroupMembers
	MaxBlocks = c.Blocks
	MaxSourceAttachments, MaxAttachmentHeads = c.Attachments, c.AttachmentHeads
	MaxUpstreamEntries, MaxEntryVersions, MaxUpstreamKeys = c.UpstreamEntries, c.EntryVersions, c.UpstreamKeys
	MaxUpstreamCells, MaxTenantCells, MaxDiscoveredNames = c.UpstreamCells, c.TenantCells, c.DiscoveredNames
	MaxCredentials = c.Credentials
	MaxHold, MaxKeyLifetime, MaxIssuerTokenLifetime, MaxRetentionGrace = c.MaxHold, c.PublisherKeyLifetime, c.IssuerTokenLifetime, c.RetentionGrace
}

// CurrentCeilings are the ceilings in force.
func CurrentCeilings() Ceilings {
	return Ceilings{
		Channels: MaxChannels, Upstreams: MaxUpstreams, PublisherKeys: MaxPublisherKeys,
		SigningKeys: MaxSigningKeys, Issuers: MaxIssuers, Grants: MaxGrants, PackageGroups: MaxPackageGroups,
		GroupMembers: MaxGroupMembers, TenantGroupMembers: MaxTenantMembers, Blocks: MaxBlocks, Attachments: MaxSourceAttachments,
		AttachmentHeads: MaxAttachmentHeads, UpstreamEntries: MaxUpstreamEntries,
		EntryVersions: MaxEntryVersions, UpstreamKeys: MaxUpstreamKeys, UpstreamCells: MaxUpstreamCells,
		TenantCells: MaxTenantCells, DiscoveredNames: MaxDiscoveredNames, Credentials: MaxCredentials, MaxHold: MaxHold,
		PublisherKeyLifetime: MaxKeyLifetime, IssuerTokenLifetime: MaxIssuerTokenLifetime, RetentionGrace: MaxRetentionGrace,
	}
}
