// Package knoll holds the license files of Knoll, so that each program carries them and can
// show them: `knoll licenses` and GET /licenses/{file} of the local server.
package knoll

import _ "embed"

// License is LICENSE: the Apache License 2.0, the license of Knoll.
//
//go:embed LICENSE
var License string

// Notice is NOTICE: the copyright and the attribution notices that a redistribution must keep.
//
//go:embed NOTICE
var Notice string

// ThirdPartyLicenses is THIRD_PARTY_LICENSES: the licenses of the third-party software in Knoll.
//
//go:embed THIRD_PARTY_LICENSES
var ThirdPartyLicenses string

// Summary is the short license statement that the CLI and the app show.
const Summary = `Knoll is free software under the Apache License 2.0. You may use, change and
redistribute it, also commercially. A redistribution must keep the LICENSE and
NOTICE files (the attribution).

Knoll comes with ABSOLUTELY NO WARRANTY: it is provided "AS IS", without
warranties or conditions of any kind, and no contributor is liable for any
damages from its use (sections 7 and 8 of the license).
`

// Files maps the names of the license files to their text.
var Files = map[string]string{
	"LICENSE":              License,
	"NOTICE":               Notice,
	"THIRD_PARTY_LICENSES": ThirdPartyLicenses,
}
