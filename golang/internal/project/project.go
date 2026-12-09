// cspell:ignore doub

// Package project holds project-wide strings: the name of the product and the values
// derived from it, which the rest of the code takes only from here.
package project

import "strings"

// Name is the project and binary name. It is a variable, so that scripts/build.sh sets it
// with -X from PROJECT_NAME; the values below follow it.
var Name = "mega-doub"

// DefaultConfigPath is the configuration file used when --config is not given.
var DefaultConfigPath = "/usr/local/etc/" + Name + "/main.yaml"

// DataDir is the default root of the copy and state directories.
var DataDir = "/var/lib/" + Name + "/"

// EnvPrefix starts the names of the environment variables of the product: the name in
// upper case with underscores instead of dashes and a trailing underscore.
var EnvPrefix = strings.ToUpper(strings.ReplaceAll(Name, "-", "_")) + "_"
