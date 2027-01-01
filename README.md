# dgop

![dgop showing CPU, memory, processes and network activity in a terminal](docs/screenshots/gop.png)

[![Documentation](https://img.shields.io/badge/docs-duxlabs.dev-9ccbfb?style=for-the-badge&labelColor=101418)](https://duxlabs.dev/docs/dgop)
[![GitHub Release](https://img.shields.io/github/v/release/duxlabs-dev/dux-gop?style=for-the-badge&labelColor=101418&color=a6da95)](https://github.com/duxlabs-dev/dux-gop/releases)
[![Arch Linux](https://img.shields.io/archlinux/v/extra/x86_64/dux-gop?style=for-the-badge&labelColor=101418&color=f5a97f)](https://archlinux.org/packages/extra/x86_64/dux-gop/)
[![GitHub License](https://img.shields.io/github/license/duxlabs-dev/dux-gop?style=for-the-badge&labelColor=101418&color=b9c8da)](https://github.com/duxlabs-dev/dux-gop/blob/master/LICENSE)

API and CLI for system and process monitoring from Dux Labs

DMS uses `dgop` for the system monitor. Run it in a terminal, use the [HTTP API](#api) from your own app, or import the same [Go package](#go) the shell uses.

If all you need is CPU and memory usage, you don't have to collect the process list every couple of seconds.

## Install

Grab the binary for Linux, FreeBSD or macOS from [Releases](https://github.com/duxlabs-dev/dux-gop/releases) or use your [distro package](https://duxlabs.dev/docs/dgop/).

### Dependencies

If you have Go 1.27 or newer, you can install the CLI directly.

```sh
go install github.com/duxlabs-dev/dux-gop/cmd/dgop@master
```

## Usage

### CLI

```sh
dgop meta --modules cpu,memory --json
dgop processes --sort memory --limit 10
dgop process --pid $$
```

For CPU usage over a specific interval, pass the cursor from the first reading back on the next call. This example uses `jq`.

```sh
cursor=$(dgop cpu --json | jq -r '.cursor')
sleep 3
dgop cpu --json --cursor "$cursor"
```

## API

`dgop server` listens on port 63484 by default. To keep it on localhost, run

```sh
API_PORT=127.0.0.1:63484 dgop server
```

Open [the docs](http://127.0.0.1:63484/docs) to try the endpoints in your browser. If you're generating a client, the same server gives you the OpenAPI 3.1 spec at [`/openapi.json`](http://127.0.0.1:63484/openapi.json) or [`/openapi.yaml`](http://127.0.0.1:63484/openapi.yaml).

From another terminal, get CPU and memory usage in one request, then list the ten processes using the most memory.

```sh
base=http://127.0.0.1:63484
curl -fsS "$base/gops/meta?modules=cpu,memory"
curl -fsS "$base/gops/processes?sort_by=memory&limit=10"
```

`GET /gops/modules` lists the modules you can pass to `/gops/meta`. To measure CPU usage between requests, take `cpu.cursor` from the first response and pass it as `cpu_cursor` on the next call to `/gops/meta`.

### Go

Run `go get github.com/duxlabs-dev/dux-gop/gops@master` in your module first.

```go
package main

import (
	"fmt"
	"log"

	"github.com/duxlabs-dev/dux-gop/gops"
)

func main() {
	monitor := gops.NewGopsUtil()
	defer monitor.Close()

	cpu, err := monitor.GetCPUInfo()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("CPU usage: %.1f%%\n", cpu.Usage)
}
```

See [gops](gops) for the other collectors and [api](api) for the HTTP server.

## Contributing

Questions and bug reports go in [Issues](https://github.com/duxlabs-dev/dux-gop/issues). PRs are welcome. Include the command, OS and hardware for a reading that looks off. See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE) · Copyright © 2025–2027 Dux Labs
