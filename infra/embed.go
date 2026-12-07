// Package infra embeds AWS CloudFormation templates shipped with fleet.
package infra

import _ "embed"

// InboxCloudFormationYAML is the CloudFormation template deploying the HTTP API v2 -> SQS event inbox.
//
//go:embed inbox.yaml
var InboxCloudFormationYAML string

// LightsailProxyCloudFormationYAML is the CloudFormation template deploying the DDoS-hardened
// AWS Lightsail WireGuard + nftables UDP proxy for a home lighthouse.
//
//go:embed lightsail-proxy.yaml
var LightsailProxyCloudFormationYAML string
