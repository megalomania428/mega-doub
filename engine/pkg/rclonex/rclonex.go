// cspell:ignore rclonex

// Package rclonex links all the backends of rclone into the process and describes them
// and the global options of rclone for the check of the configuration. It also sets up
// the global state of rclone once for the process and opens the sessions of the sources
// that run rclone in parallel, each with its logger, masks, settings and statistics.
package rclonex

import (
	// Every backend of rclone registers itself in fs.Registry in its init.
	_ "github.com/rclone/rclone/backend/all"
)
