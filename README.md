# ticrypt-file-copy [ticp]

## About
Simple CLI/Library to copy files at high speed

## Features
- High speed file copy
- Daemon mode (Accepts requests over a tcp websocket)[In testing]
- Benchmark mode
- Progress bar
- CLI interface
- Recovery Mode

## Benchmark
| Copy Mechanism | File Size | Rate of Copy            |
|----------------|-----------|-------------------------|
| DD             | 1Gb       | 220.7 MB/s              |
| DD             | 5Gb       | 224.2 MB/s              |
| Rsync          | 1GB       | 302.5 MB/s              |
| Rsync          | 5GB       | 322.1 MB/s              |
| cp             | 1GB       | 547.4 MB/s              |
| cp             | 5GB       | 558.5 MB/s              |
| ticp           | 1GB       | 919.0 MB/s              |
| ticp           | 5GB       | 1043.8 MB/s             |

## How it works
Basic principle is to use memory that is allocated using MMAP. This allows us to get page aligned memory instead of getting random memory on the heap. When we copy files using this memory we are able to levarage Direct Memory Access (DMA) which is much faster.

We are also maximising the performance by using a gorutine(for non-go users Goruoutine is a thread) for read and a separate gorotuine for write. We have a read buffer and a write buffer which are individually provisioned using MMAP. We switch between the read and write buffer when the read buffer is full and the write buffer has been written to disk. This allows us to squeeze the maximum performance out of the system when the write is slower, since we already have the read buffer ready to go by the time the write completes.

We tried to use DirectIO but as explained in this thread, we were getting much worse performance with it
https://github.com/ncw/directio/issues/2

## Configuration
The daemon reads `/etc/ticp/ticp.conf` (TOML). Without it, it uses defaults that allow only "localhost", which never
matches a connection's address, so the RPM installs this file:

```toml
[server]
# Addresses that may connect, as IP addresses: the tiCrypt VM service on this host connects from 127.0.0.1.
allowed_hosts = ["127.0.0.1", "localhost"]
# Not read yet: the daemon listens on localhost:4242
port = "4242"

[storage]
# The recovery database (path/db), used by "ticp recover" and when the daemon starts
db = "ticp.db"
path = "/var/lib/ticp"

[copy]
# Default chunk size, in MB
chunk_size = 4
```

## Install (RPM)
On the host that runs the tiCrypt VM service (`ticrypt-vm`), from the backend's RPM repository:

```sh
dnf install ticp
```

This installs `/usr/bin/ticp`, `/etc/ticp/ticp.conf` and the `ticp` systemd service, and starts the service (as root,
since drive files belong to root; it is restarted when it fails). Then set `ticrypt.vm.copy-utility.enabled = true` in
the VM service's configuration and restart `ticrypt-vm`: copying a drive to another pool and moving it there use ticp.

## Packaging
The RPM's version is `current_version` in `.bumpversion.toml`; add a `%changelog` entry for it to
`package/ticp.spec.in` first.

```sh
make rpm-container                 # builds build/rpms/ticp-<version>-1.el.x86_64.rpm in a Rocky Linux 8 container
make sign GPG_NAME=<key>           # signs it with the backend's RPM key
make publish                       # copies it to the backend's RPM repository and refreshes the metadata
```

`make rpm-container` needs podman or docker on an x86_64 host, and internet access (Go and the Go modules). The
binary is built with cgo (SQLite), so it is built on EL 8, the oldest release in use; it runs on EL 9 and 10 too.

## Build
```make build```

## Install from source
```make install```

## Usage

### CLI Usage
```
NAME:
   ticrypt-file-copy - Hight performance tool to copy files

USAGE:
   ticp [source] [destination]

COMMANDS:
   start-daemon, d  Start the daemon
   benchmark, b     Run the benchmark
   help, h          Shows a list of commands or help for one command

GLOBAL OPTIONS:
   --help, -h  show help
```

### Websocket Usage

Run the daemon using the following command
```ticp start-daemon```

The server listens on port 4242. The server accepts JSON messages in the following format

```json
{
 msg_id: ""
 event: ""
 data: {
     .......   
    }
}
```
Event can be {"copy", "benchmark", "stop"}

Data for copy and benchmark event is 
```json
{
 sourceFilepath: ""
 destinationFilePath: ""
 chunkSize: ""
}
```
Chunk size is in MB and is optional

{"stop"} event does not require any data

### Using as a Library in Go Code

```golang
   err := copy.NewCopier(source, destination, config.Copy.ChunkSize, progress).Copy(copy.Read, copy.Write)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return err
	}
```

Copy object accepts custom Read and Write functions to suit your needs, or can be used with the default implementations
Read function needs to be implemented as follows
```golang
Read func(c *Copier){
   <implementation>
}
```
Write function needs to be implemented as follows
```golang
Write func(c *Copier) <-chan int{
   <implementation>
}
```






