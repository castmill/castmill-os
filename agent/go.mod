module github.com/castmill/castmill-os/agent

go 1.24.0

// The Go the image is built with (OE-core's go recipe, kas/*.lock.yml):
// CI tests with it, and the castmill-agent recipe refuses another.
toolchain go1.26.10

require (
	github.com/BurntSushi/toml v1.6.0
	github.com/godbus/dbus/v5 v5.2.4
	golang.org/x/sys v0.38.0
)
