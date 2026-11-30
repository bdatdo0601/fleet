// Package infra embeds AWS CloudFormation templates shipped with fleet.
package infra

import _ "embed"

// InboxCloudFormationYAML is the CloudFormation template deploying the HTTP API v2 -> SQS event inbox.
//
//go:embed inbox.yaml
var InboxCloudFormationYAML string
