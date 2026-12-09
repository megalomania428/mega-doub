// cspell:ignore rclonex

// Package rclonex links all the backends of rclone into the process and describes them
// and the global options of rclone for the check of the configuration.
package rclonex

import (
	// Every backend of rclone registers itself in fs.Registry in its init.
	_ "github.com/rclone/rclone/backend/all"
)
