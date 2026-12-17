// cspell:ignore mongodump mongoexport mongox

// Package mongox links mongodump, mongoexport and the MongoDB driver into the process
// and sets up the global logger of mongo-tools once for the process. The import alone
// already sets the minimum wire version and the server version of the driver in the init
// of mongo-tools, which Configure does not change.
package mongox

import (
	// The sources of MongoDB run mongodump and mongoexport in the process, the driver
	// connects them to the server.
	_ "github.com/mongodb/mongo-tools/mongodump"
	_ "github.com/mongodb/mongo-tools/mongoexport"
	_ "go.mongodb.org/mongo-driver/v2/mongo"
)
