# Introduction

> **Reference repository.** The official repository for this Accessolutions fork is [accessolutions/NVDA-Remote-GO](https://github.com/accessolutions/NVDA-Remote-GO), branch `main`. All development happens there. The repository [accessolutions/NVDA-Remote-GO-Server](https://github.com/accessolutions/NVDA-Remote-GO-Server) is a read only public mirror, regenerated from `main` without the administration dashboard, the geolocation and the Accessolutions deployment scripts. Do not commit to the mirror directly. The original upstream project is [tech10/nvdaRemoteServer](https://github.com/tech10/nvdaRemoteServer).

Welcome to the server for the NVDARemote addon, written in the [Go programming language.](https://golang.org/) The idea for this program was enspired by [the one released here.](https://github.com/jmdaweb/NVDARemoteServer)

The original server for the addon is written in [Python,](https://www.python.org/) which works well enough under most circumstances. However, there were a few reasons why I wanted to write the server in Go.

- Performance. Go can be much faster than Python if you write your program properly.
- Automatic generation of the self-signed certificate, if desired. Both the addon and the server utalize self-signed SSL certificates, and the addon originally didn't verify a certificate's authenticity before connecting. This has since been updated. I wanted a program that would automatically generate the needed certificate, store it in memory, and use it until the program is terminated.
- Less memory should be used by the Go program.
- Easy to compile on other operating systems without changing the code base much, if at all.
- Can be compiled into a static, position-independent binary if desired, for use across systems using different libraries.
- Should be able to easily upgrade a program to utalize the latest version of Go without changing API calls within the program.


## Goals

My goals for this project are to create a stable server for the NVDARemote addon, which will be fast and have an efficient memory footprint. Configuration of the program will be done through the command line. Any log output can easily be redirected by the various facilities across operating systems, so a log file wouldn't need to be implemented by the program.


# Downloading / installation

## Binary releases

On the [releases](https://github.com/tech10/nvdaRemoteServer/releases) page, there are compiled binaries for various operating systems and architectures that Go supports. I have made an effort to ensure each binary is a completely static build, and thus, not dependent on any libraries that may or may not be used in different operating systems upon which the program can be run. Since there are numerous systems and configurations available for use, the download and installation of the server's binary builds won't be completely covered in this documentation.

Due to some recent deprecation notices in Goreleaser, the following changes have been made to the archive file format.

- The architecture format has changed. Most notibly, x86_64 is now amd64, i386 is 386, aarch64 is arm64.
- Operating system formats have been changed. For the most part, the capital letters have been removed from the operating system formats. Windows is windows, OpenBSD is openbsd, etc. The most significant of these changes is that macOS will be replaced with darwin. Any scripts that update the server from the GitHub releases will need to be updated accordingly, so as to reflect these changes.

Some basic instructions to download and use the binary on Linux using a x86_64 architecture would be the following, for example.

```console
# Assume wget is installed.
# First, download the latest archive.
$ wget https://github.com/tech10/nvdaRemoteServer/releases/latest/download/nvdaRemoteServer_linux_amd64.tar.gz
# Use tar to extract the archive and change to the directory.
$ tar -axf ./nvdaRemoteServer_linux_amd64.tar.gz
$ cd ./nvdaRemoteServer_linux_amd64
# Copy the binary to the users bin directory, for example.
$ cp -a ./nvdaRemoteServer ~/bin/
# Clean up after yourself by removing what you don't need.
$ cd ../
$ rm -r ./nvdaRemoteServer_linux_amd64*
```

A sample systemd service file is also available within the archive, which is for use on systems using systemd. Configuration of systemd with this server is outside the scope of this documentation, as there are numerous configurations available for use with systemd.


### Note on creating packaged releases

There are currently no packaged releases of this program, requiring manual installation. If this server is packaged into a release that can be easily installed on an operating system, please include the license along with the binary.


## Go

With the latest version of Go installed, use the following command.

```console
$ go install github.com/tech10/nvdaRemoteServer@latest
```

This should download and compile the latest code, placing the binary within your GOBIN environment variable. Presuming you have the GOBIN in your path, you will be able to execute it fairly easily. If not, you will need to update your path or execute the binary with its full path.


### Static build

If you require a completely static build of the program, you can clone the GitHub repository and execute the bash script. So long as you have [musl libc](https://www.musl-libc.org/) installed, and musl-gcc in your path, you can do the following:

```console
$ git clone https://github.com/tech10/nvdaRemoteServer
$ cd ./nvdaRemoteServer
$ ./build-static.sh
```

Installing musl libc is beyond the scope of this document, and is specific to your Linux distribution.


## Reliability limits

The server protects itself, and the other clients, from a connection which misbehaves:

- A client which reads too slowly is disconnected once 4096 messages or 32 MiB are waiting for it. It never delays the other clients of its channel.
- A connection has 10 seconds to complete the TLS handshake, then 60 seconds to join a channel.
- A message is limited to 256 KiB before joining a channel, and 64 MiB afterwards. The HTTPS relay has its own limits, set by the `-http-max-*` parameters.
- One public address (or IPv6 /64 network) can hold 200 connections, and the server 4000 in total. Local and private addresses are only counted in the total, since a proxy may stand for many users.
- Large messages share 256 MiB of memory, 80 MiB for one address. A client which goes over it is disconnected.
- An address which tries 30 different keys where nobody is waiting has to wait up to 10 minutes before trying others. The keys it already used keep working.
- An unexpected error while serving a client is logged and only disconnects this client.
- The server checks every 30 seconds that it still answers. After 5 failures in a row, it logs what it was doing and exits, so that its supervisor starts it again.
- The server starts with all of its listeners or not at all: if one port is already in use, it exits with an error. Run it under a supervisor, such as systemd or Docker with a restart policy, so that it is started again.


## Docker

Thanks to a feature request in [issue 1,](https://github.com/tech10/nvdaRemoteServer/issues/1) a Dockerfile has been added. Automatically built and published images with GitHub actions are currently placed on the GitHub Container Registry, a service that is in public beta. As such, this service is subject to change until it's announced as stable. I don't anticipate many changes to the service, so everything ought to continue working as is.

All example commands expose the host networking to the docker image, which is the quickest means of hosting the service without any difficulty. There are other ways, but they won't work as well with IPV6 unless you set it up, and are beyond the scope of this document.

By default, the docker image will contain the certificate within the GitHub repository, and utalize it. This will prevent entropy difficulties on systems that may not be able to generate their own certificates quickly. This can be altered by the user at the run time of the Docker image. Presuming your image is tagged nvdaremoteserver, here is a sample command.

```console
$ docker run --network host -v nvdaremote-data:/data nvdaremoteserver /nvdaRemoteServer -ws-address :443 -admin-password-file /data/admin.hash
```

This will run the Docker image with the two parameters every installation needs, a WebSocket listener for the administration dashboard and a file for its password, and let the server choose its own defaults for the rest. The `nvdaremote-data` volume keeps the password, the history and the blocked addresses when the container is replaced. This will prevent it from automatically using the included certificate within the git repository. To use the included certificate, you can use the minimal examples below.


### Downloading the Docker image

#### GitHub Container Registry

The automatically built images are [located here.](https://github.com/users/tech10/packages/container/package/nvdaremoteserver-docker) Provided on that page is a command you can copy to the clipboard which should pull the latest image. Here is an example use of downloading and running the image.

```console
$ docker pull ghcr.io/tech10/nvdaremoteserver-docker:latest
$ docker run --network host -v nvdaremote-data:/data ghcr.io/tech10/nvdaremoteserver-docker:latest
```


#### Docker Hub

Images are available on [Docker Hub.](https://hub.docker.com) They are not automatically built as they once were, due to that feature leaving free accounts on June 18, 2021. The images may not be as up to date as those on GitHub. Here is an example to pull the latest image and run it.

```console
$ docker pull tech10/nvdaremoteserver
$ docker run --network host -v nvdaremote-data:/data tech10/nvdaremoteserver
```


### Manually build docker image

Clone the repository, and from within the directory, build a Docker image, then run it. Some sample commands are below, one of which will update the certificate from the repository, rewriting it to a freshly generated certificate. To update the certificate, you need go installed, as documented within the shell script. If you simply want to build the docker image, remove the command updating the certificate. You only need Docker installed in order to build the image.

```console
$ git clone https://github.com/tech10/nvdaRemoteServer
$ cd ./nvdaRemoteServer
$ ./update-cert.sh
$ docker build -t nvdaremoteserver-docker .
$ docker run --network host -v nvdaremote-data:/data nvdaremoteserver-docker
```


# About the included certificate

The included certificate file is a single file that contains an automatically generated self-signed certificate from this program, along with its private key. They are both encoded in the same pem format that the official addon uses. Before every release, a new certificate file is generated and uploaded to the GitHub repository. For now, this is how it is placed in the Docker images, and how it is made available to other users. This is subject to change in the future.


# Usage

```console
$ nvdaRemoteServer [-pid-file /path/to/pid/file] [-conf-file /path/to/configuration/file] [-conf-read=true] [-gen-conf-file /path/to/generated/configuration/file] [-gen-conf-dir=false] [-create=false] [-address :6837] [-ws-address :443] [-ws-path /] [-ws-raw=true] [-http-relay=false] [-http-path /remote/http/v1] [-http-v2=false] [-http-v2-path /remote/http/v2] [-http-stream-keepalive 15] [-http-poll-wait 25] [-http-session-ttl 120] [-http-max-sessions 1000] [-http-max-sessions-per-ip 20] [-http-max-message-bytes 1048576] [-http-max-batch-messages 32] [-http-max-pending-bytes 4194304] [-sni-route turn.example.com=127.0.0.1:5349] [-cert-file /path/to/ssl/certificate] [-key-file /path/to/ssl/key] [-gen-cert-file /path/to/created/cert/file] [-motd "Example message of the day."] [-motd-always-display=false] [-send-origin=true] [-screen-share=false] [-turn-url stun:turn.example.com:3478] [-turn-secret secret] [-turn-secret-file /path/to/turn/secret] [-turn-ttl 3600] [-log-level=0] [-log-file /path/to/log/file] [-admin=true] [-admin-path /admin] [-admin-data-file /data/admin-history.db] [-geoip-api-url https://ipwho.is] [-launch=true]
```

Please note that the brackets around a parameter indicate that it is optional.


## Parameters

### Optional

#### `-conf-file`

This is a path to an existing configuration file. If the configuration file can't be read, the program will alert you and exit with an error.

When reading a configuration file, all command line parameters take priority over anything within a configuration file. For example, if you create a configuration file, then later decide you wish to listen on a different address, the address you specify, presuming it isn't the default address, will be used over that in the configuration file.

Configuration files are searched for automatically in two places if this parameter is not supplied. First, if a file named nvdaRemoteServer.json is found in the current working directory, it will be read. Second, the users configuration directory will be searched for a directory named nvdaRemoteServer, and a configuration file with the previously stated name. If neither of these files are found, and you don't specify a configuration file, the program will continue execution.

If a configuration file you specify is invalid, the program will exit after telling you what error has been encountered. If you haven't specified a configuration file, but one is found in one of the searched directories that is invalid, you will be alerted and the program will continue execution with any given command line parameters.

If a configuration file is successfully read, and isn't in the current working directory, the program will change its working directory to that of the configuration file that was read. Any relative parameters to files, such as nvdaRemoteServer.log for a log file, will be created and written to under the configuration file directory.

If a configuration file is read, and using default parameters, you will be alerted that the configuration file is using default parameters and none is needed. The program will then continue execution.


#### `-conf-read`

This will choose whether or not the program will read a configuration file. If set to false, no configuration file will be read, the program will warn you of this, then continue execution. If you have set the `-conf-file` parameter, it will be reset to its default value and the program will warn you of its reset.


#### `-gen-conf-file`

This is a path to a configuration file the program will attempt to generate from given command line parameters. If you have only specified the generation of a configuration file, no configuration file will be generated, you will be alerted on the info log level, and the program will continue execution with the default parameters.

When generating a configuration file, you can automatically specify a generated certificate file that will be used for the cert and key parameters. This can be done by specifying the `-gen-cert-file` parameter, but not specifying the `-cert-file` or `-key-file` parameters.

If the configuration file generation is successful, the working directory will be changed to that of the configuration file, if different than the current working directory. This will occurr if creating a user configuration, for example.


#### `-gen-conf-dir`

This will generate a configuration directory for the currently running user if set to true. If the directory doesn't exist, it will be automatically created, if possible. If it can't be created, you will be alerted with an error and the program will abort execution. The program will tell you what path is used for the generation of the configuration file and directory, so you can find it later if you desire.


#### `-create`

If set to true, this parameter will attempt to create directories upon any operation that requires writing to a file. The default is false.

This parameter is temporarily set to true if you specify that a user configuration directory is to be generated.


#### `-pid-file`

Path to a file where the process ID is stored.

This file will only be created once the server has successfully started, and will be removed upon shutdown. This could be useful if you've started the program in the background, and wish to kill the process without searching for its process ID by name. If the program fails to create the file, it will warn you via the debug log level and continue execution.


#### `-address`

Address for the program to listen for incoming connections on in the form ip:port. By default, all addresses are used, and the server accepts connections on port 6837. This can be declared more than once.

If you want to listen on an IPV6 address, the address must be surrounded by brackets. The address must also be on an interface for your computer. For example, this type of parameter can be used.

`[fd80::ffe8]:6837`

So long as that is a valid IPV6 address on one of your network interfaces, this example in the local prefix of IPV6 addresses, you will be able to listen for incoming connections to the server. To listen on only IPV6 addresses, use the following example.

`[::]:6837`

To listen on an IPV4 address, it's as simple as using a valid parameter such as the following example, which will listen on all IPV4 addresses only.

`0.0.0.0:6837`

The default port, if no address is declared, is 6837. Valid port numbers are between 1 and 65536. When declaring an address for the server to listen on, you must also declare a port, or the parameter will be invalid. You need not declare an address, however. For example, if you want to listen on all addresses, but use port 5000, use the following.

`:5000`


#### `-ws-address`

Address the server will listen on for secure WebSocket (wss) connections, in the same ip:port form as `-address`, such as `:443`. This lets clients connect through corporate HTTP proxies that only allow HTTPS traffic. It can be declared more than once. If it is unset, no WebSocket listener is started.

By default, these addresses also accept the historic newline delimited NVDA Remote protocol, so a single port serves both the older and the newer clients. See `-ws-raw` below.


#### `-ws-path`

URL path on which the server accepts WebSocket connections, such as `/` or `/ws`. The default is `/`.


#### `-ws-raw`

Also accept the historic newline delimited NVDA Remote protocol on the `-ws-address` addresses. It defaults to true.

Once the TLS handshake is complete, the server looks at the first decrypted byte. The historic protocol is a stream of JSON objects, so it always starts with an opening brace, while a WebSocket client always starts with an HTTP request line. The two are never ambiguous, so both protocols can share the same address and the same certificate.

This is what allows older clients configured on port 443 to keep connecting without being reconfigured. Set this parameter to false to restore the WebSocket only behavior. It has no effect on the `-address` listeners, which always speak the historic protocol.

A full description of the design, the tests and the rollback procedure is available in [TCP-and-WebSocket.md](TCP-and-WebSocket.md).


#### `-http-relay`, `-http-path`, `-http-v2`, `-http-v2-path`, `-http-stream-keepalive` and HTTPS relay limits

The classic HTTPS relay is disabled by default. Set `-http-relay=true` to
enable it on every `-ws-address` listener. It requires at least one WebSocket
HTTPS listener and uses the same certificate and TLS endpoint; it does not
open another port.

The default API path is `/remote/http/v1`. The API uses ordinary HTTP/1.1
requests and long polling, not a WebSocket upgrade. `-http-path` changes the
path prefix and must not be the same as `-admin-path` or the WebSocket path.

The v2 streaming API is disabled by default. Set `-http-v2=true` in addition
to `-http-relay=true` to expose a server-sent events stream at
`/remote/http/v2`. The v2 route uses the same TLS listener, session
authentication and limits as v1. `-http-v2-path` changes its path prefix and
must differ from the v1, admin and WebSocket paths. The
`-http-stream-keepalive` value is the interval, in seconds, between keepalive
comments sent on an otherwise idle stream.

The remaining flags bound the long-poll wait, session lifetime, total and
per-address session counts, message size, batch size and pending outbound
data. Their defaults are suitable for an initial deployment and should be
adjusted only after testing file transfer and audio workloads:

```console
$ nvdaRemoteServer -conf-read=false -cert-file /path/fullchain.pem \
	-key-file /path/privkey.pem -ws-address :443 -ws-path / \
	-http-relay=true -http-path /remote/http/v1 \
	-http-v2=true -http-v2-path /remote/http/v2 \
	-http-stream-keepalive 15
```

Keep `-http-relay=false` during a normal server upgrade. Validate the API on a
pre-production listener first, then enable it explicitly and monitor the
session, stream and poll counters before offering it to users. Leaving
`-http-v2=false` keeps existing clients on v1 without changing the v1 API.


#### `-sni-route`

Forward the TLS connections asking for a given server name to another TCP endpoint, in the format `name=host:port`, such as `turn.example.com=127.0.0.1:5349`. It can be declared more than once. If it is unset, nothing is routed and the server behaves exactly as before.

Corporate networks routinely allow port 443 and block everything else. The TURN server used by screen sharing then becomes unreachable on its own ports, and screen sharing fails as soon as the two machines are not on the same network, even though signaling works. This parameter lets a TURN server share port 443 with this server.

The server name is read from the ClientHello **before** the TLS handshake takes place, and matching connections are forwarded untouched, so the target service performs its own handshake and presents its own certificate. Connections asking for any other name, **including those that send no name at all**, are served normally: older clients are unaffected.

This is not the same mechanism as `-ws-raw`, which distinguishes protocols *after* the handshake. Both can be used together.

Routing inside the server, rather than putting a TCP proxy in front of it, keeps the real source address of every client, which the administration history and the geolocation depend on.

Example, with coturn listening on 5349 and its own name in the certificate:

```
-ws-address :443
-sni-route turn.example.com=127.0.0.1:5349
-screen-share
-turn-url turns:turn.example.com:443?transport=tcp
-turn-secret-file /data/turn.secret
```


#### `-cert-file`

This is the path to the SSL certificate the program will use to communicate securely, as the NVDA addon uses TLS for secure communication.

The server notices within a minute that the certificate and key files have been replaced, and uses the new ones without restarting. A warning is logged when the certificate expires in less than two weeks.


#### `-key-file`

This is the path to the SSL key. Both the certificate and key file need to exist and be accessible by the program, or the program will refuse to start. It only generates its own certificate when these parameters are left empty.


##### Note about the cert and key files

If you are using the official NVDA addon as a server, or the unofficial one I linked above, you are welcome to use the same server.pem file for the certificate and key. The server should load successfully under this configuration. If you choose to generate a certificate file, the key and certificate will be in a single file, just as they are with the official addon.

If the certificate and key files both exist and fail to load a valid SSL key pair, the program will terminate rather than falling back on automatic self-signed SSL key generation.


#### `-gen-cert-file`

Path to a location where a file can be written with the automatically generated certificate and key.

When the program generates its own self-signed certificate, you can optionally write this certificate to a file, so as to easily use it again in the future. The certificate and key will be written to a single file. If the file can't be written, the program will warn you via the debug log level and continue execution.


##### Notes on self-signed certificate generation

The certificate that this program generates will allow for secure verification. However, like the certificate packaged by the addon, you can't verify it by using any certificate authority. If you know that you have generated the certificate, you can allow the addon to connect by trusting its fingerprint. Alternatively, you could get a verified certificate from Letsencrypt, or another certificate authority and use that, as the addon will make sure the certificate can be verified as secure.

To generate the certificate, the program will use a source of random entropy that is cryptographically secure. This can be a problem on servers that are headless, meaning you access them remotely only. However, daemons such as Haveged exist to provide your system with available entropy that can be utalized.

As a result of the secure random number generator, along with the various algorithms needed to generate the keys, the generation of a self-signed certificate can take some time, anywhere between three to ten seconds in the best case sanario. If the program takes longer than thirty seconds to generate the certificate, it is probably hanging as it waits for available entropy to complete random number generation. Once the key is generated, the program will run with its full performance.

If the self-signed certificate takes a particularly long time to create on your system, you can elect to write the certificate to a file as documented above, and optionally do only that by setting the launch parameter to false, which is documented below. You could then launch the server with the generated certificate file as the parameter for the cert and key parameters, preventing long start times on systems with slow processors or entropy difficulties. Alternatively, you could have someone else generate a certificate for you with this program, then send it to you via a secure method of transfer. The final method would be using the certificate file included in this repository, though this may be less secure than the other methods outlined. This is no more secure than the official addon, which packages its own certificate rather than generating it.


#### `-motd`

Enter a message of the day for your server. You probably want to quote this string in the shell, ensuring spaces will be escaped properly, as in the example command line parameter.


#### `-motd-always-display`

Force the client to display the message of the day from the server, even if it hasn't changed since you last connected. This value is a boolean, so it can be true, false, 1, or 0. The numbers 1 and 0 are the same as true and false.


#### `-send-origin`

By default, when the server receives a message from a client, it will send that same message to all clients that need to receive it, but it will add an origin field to that message. This requires that the message be decoded into a value the program can more easily manipulate, an origin message added to it, then encoded back to the value that will be sent to all clients. This could cause a slight performance hit. You can disable this feature by setting it to false, if desired, though you might find some things don't work properly for you if you do so. If you set this to false, the server will warn yu that it may impact the functionality of clients when the origin field is required.


#### `-screen-share`

Enable relaying of WebRTC screen sharing signaling between clients. This is disabled by default, so upgrading the server changes nothing for existing deployments.

When enabled, clients may advertise their supported features through a `capabilities` message and exchange session descriptions and ICE candidates through the server. Only signaling transits, which amounts to a few kilobytes per session. **Audio and video never pass through the server**, they travel directly between the two clients, or through a TURN relay when a direct connection cannot be established.

Signaling messages are routed to a single target client rather than broadcast, and are refused when the sender or the target is a master that has not been authorized on a locked channel. A rate limit is applied per client.

Clients that do not advertise the screen sharing capability never receive these messages, so older clients are unaffected.


#### `-turn-url`

A STUN or TURN URL handed to clients that ask for ICE servers, such as `stun:turn.example.com:3478` or `turn:turn.example.com:3478?transport=udp`. You may declare this parameter more than once. It requires `-screen-share`.

Without a TURN relay, clients located behind restrictive firewalls will fail to establish a direct connection.


#### `-turn-secret`

The shared secret used to derive ephemeral TURN credentials. It must match the `static-auth-secret` of your TURN server, such as coturn, configured with `use-auth-secret`.

The secret itself is never sent to clients. Each client receives a username and password that expire, which prevents your TURN server from being used as an open relay.

Prefer setting this through a configuration file, since command line parameters are visible to other users of the machine through the process list.


#### `-turn-secret-file`

Read the shared TURN secret from a file instead of passing it on the command line or storing it in the configuration file. Leading and trailing whitespace is stripped.

This is the recommended way of providing the secret. The file is read once at startup, and the server refuses to start if the file is missing or empty. Restrict its permissions so that only the account running the server can read it.

When both `-turn-secret` and `-turn-secret-file` are given, the file takes precedence.


#### `-turn-ttl`

The lifetime in seconds of the ephemeral TURN credentials handed to clients. It defaults to 3600.


#### `-log-file`

Choose a file for the program to log its data. Any logged information will always be sent to the console, but in addition to this, a log file can also be used. By default, logged data is only sent to the console.

If the server is not being launched, no log file will be written, the program will warn you, then continue execution.


#### `-log-level`

This will choose what you want logged. The default level is 0.


##### Logging Levels

Each level above the previous will also log what the prior level is logging. For instance, 1 will log both levels 0 and 1.

- -1 will disable logging, with the exception of error messages, which are always logged. This includes panicks, which crash the program.
- 0 will log when the server has started, stopped, or if an error has occurred that isn't severe enough to be logged at all times.
- 1 will log information about which clients connect, logging both their ID and IP address.
- 2 will log what channels each client joins and leaves, which will contain channel passwords. Don't use this log level in production.
- 3 will log what the program is doing at each stage of its operation. Use this for debugging purposes only.
- 4 will log the protocol that the server and client are exchanging. Don't use this unless you're a developer or you want to annalize the protocol being used. This might cause a performance degrodation, since the protocol being exchanged is also sent to the console, or redirected to a file by your operating system if you've told it to do so.


#### `-launch`

By default, the server will attempt to launch itself if nothing has caused it to abort execution prematurely. If you set this parameter to false, the server will shut down immediately after most configuration is complete. This can be useful if you only wanted to generate a self-signed certificate and write it to a file, for instance.


#### `-admin`

The web administration dashboard. It is always enabled: the server refuses to start with `-admin=false`, and it requires at least one `-ws-address`, since the dashboard is served by the secure WebSocket listener. It is available at `/admin` by default. The fixed username is `administrator`; the password is defined during the first connection and can be persisted with `-admin-password-file`.

**Until the administrator password has been defined, the server refuses every NVDA Remote connection** on every listener (historic TCP protocol, WebSocket and HTTPS relay). Only the dashboard answers, so that a freshly installed server cannot be used before anyone is able to supervise it. Each refusal is logged at log level 1. Define the password once at `/admin/setup`, and use `-admin-password-file` on a persistent volume so it survives restarts. If that file exists but cannot be read, or does not contain a valid password hash, the server refuses to start instead of asking for a new password. To choose a new password, delete the file and restart the server.

After 10 failed logins from one address, further attempts from that address are refused for up to 15 minutes.

The dashboard lists the active connections with a **Désactiver** button on each row. The button cuts that connection and blocks its IP address **on its channel only**: the same address can no longer join that channel, while other connections from the same address, on other channels, are left untouched and can keep connecting. This matters because several machines behind one NAT share a public address, each with its own channel key. A connection which has not joined a channel yet is only cut, nothing is blocked. Blocks are enforced when a client sends `join`, listed in the **Machines bloquées** section below the table with the address, the channel, the identifier of the connection that was cut and the time, and lifted with **Activer**. They are stored in the administration database (`-admin-data-file`) and survive restarts.

Each row also shows when the client last sent anything (**Dernier message reçu**), and a row is marked **doublon probable** when another connection shares its address, its channel and its role: almost always the same computer, reconnected after a network cut before the server noticed that the previous connection was dead. Such a connection is removed by the server itself within about a minute: every accepted connection carries TCP keep-alive probes (15 s idle, then 5 s between probes, 4 probes) and, on Linux, a `TCP_USER_TIMEOUT` of 60 s so that a write which is never acknowledged fails instead of being retransmitted for a quarter of an hour; the server also pings every client every 30 seconds. Do not use **Désactiver** on a duplicate: the block applies to the address and the channel, so the living connection of the same computer would be cut as well. A row of type `https` with neither role nor channel is an HTTPS relay session whose owner created it but never joined; it has no TCP socket behind it and is removed by the session TTL (120 s without any message, acknowledgement, poll or stream from the client — the relay's own pings do not count as activity).


#### `-admin-path`

Change the URL path of the web administration dashboard. The default path is `/admin`.


#### `-admin-data-file`

Path to the SQLite database used by the administration history. The database
contains the connection sessions, periodic resource measurements and the list
of addresses blocked from the dashboard. If this
parameter is empty, the server stores `admin-history.db` next to the admin
password file, or in the current directory when no password file is used.
Use a persistent volume when running in Docker. Sessions and measurements
older than two years are deleted automatically. A key which nobody has
used for 90 days is hidden, except for its last two characters. A key still in
use stays readable in the whole history.

The dashboard's **Historique** link provides three views: daily, monthly and
yearly. Daily rows open a details page with hourly statistics, connection
start/end times, durations, IP addresses, roles and channels. CPU metrics show
both the global machine usage and the usage of the Go server process. Memory
metrics show both global system memory and the Go process allocation.

All history periods use the `Europe/Paris` timezone. The number of unique
connections is based on distinct IP addresses observed during the period.


#### `-geoip-api-url`

Configure the base URL of the IP geolocation API used by the administration dashboard. The default is `https://ipwho.is`. For each public client IP, the dashboard can display the city, region and country in one `Localisation` column. Lookups are asynchronous and cached for 24 hours, so they do not delay client connections and repeated connections do not consume one request each.

Set this parameter to an empty value to disable geolocation. Private, local and invalid IP addresses are never sent to the API. IP geolocation is approximate and must not be considered an exact physical address.


## Other parameters

### `version`

Print the program version, then shut down immediately. Example:

```console
$ nvdaRemoteServer version
development
$ 
```


### `buildinfo`

Print the build information, then shut down immediately. Example:

```console
$ nvdaRemoteServer buildinfo
This application was compiled with go1.20.1. It was compiled for the amd64 architecture and the linux operating system.
```


# Extra Features

This server has a few extra features that the official addon and server do not support at the moment. This list is subject to change as the addon changes.

- The official server sends all data that one connected client sends, to all other connected clients. It relies upon the addon to determine whether or not a computer needs to be controlled. This server will determine if a computer is a controller (master, or a computer being controlled (slave). If a computer is a master, any sent data is only sent to all other connected slaves. If the computer is a slave, any sent data is only sent to all other masters.
- This server can optionally send no origin field, which may result in unexpected behavior, depending on whether or not the origin field is used for anything in the future.
- This server uses the nvda_not_connected type in the protocol, which is included in the addon, but not used in any way by the official server. If you are a master and no slaves are connected to control, the server will send this type to you, which will then instruct NVDA to tell you that NVDA Remote is not connected. This can be useful feedback if you have no idea whether or not a client is actually connected to control.
- If you prefix a key with "lock_", for example, using a key called "lock_nocontrol", no master will have the ability to control a slave. The server will intercept all data sent to a slave from a master and disguard it immediately. In addition, a message of the day will be displayed upon connection to the server, notifying you that you can't control a computer if you're a master, and that no one will be able to control your computer if you're a slave. Anyone could join this channel by using the key "nocontrol" or "lock_nocontrol"
- If you use a key called "nocontrol__password__controlme" or "lock_nocontrol__password__controlme", a locked channel will be created which can be controlled by any client using the password "controlme". Any master joining with "nocontrol" will be unable to control a slave, but if a master joins with the key "nocontrol__password__controlme", they can control a slave. Note: the first client connecting with the key will be the one to set the password, regardless of whether or not this client is a master or a slave.


# Statistics

These by no means should be taken as representative of any definitive stats, but the results given by systemd's tracking of memory and CPU use can speak for themselves.

When running the servers, both the Go and Python versions, I was performing similar tasks over different periods of time, typing, reading, and doing virtually everything on the remote system, including writing this section of the document and collecting the statistics.

Here is what they gathered for both the Python and Go versions of the NVDARemote server. The Python version I was running was 3.9.2, and Go was 1.16.2.


## Python

The run time was approximately one hour.

```console
$ sudo systemctl status NVDARemoteServer
 NVDARemoteServer.service - NVDARemote relay server
 Loaded: loaded (/usr/lib/systemd/system/NVDARemoteServer.service; disabled; vendor preset: disabled)
 Active: active (running) since Tue 2021-03-23 12:37:24 MDT; 1h 0min ago
 Process: 11551 ExecStart=/usr/bin/python /usr/share/NVDARemoteServer/server.py start (code=exited, status=0/SUCCESS)
 Main PID: 11553 (python)
 IP: 4.5M in, 5.2M out
 Tasks: 5 (limit: 1151)
 Memory: 12.0M
 CPU: 1min 13.385s
```


## Go

The runtime was approximately five hours, fourteen minutes.

```console
$ sudo systemctl status nvdaRemoteServer
 nvdaRemoteServer.service - NVDARemote relay server
 Loaded: loaded (/etc/systemd/system/nvdaRemoteServer.service; enabled; vendor preset: disabled)
 Active: active (running) since Tue 2021-03-23 07:21:02 MDT; 5h 14min ago
 Main PID: 7512 (nvdaRemoteServe)
 IP: 10.6M in, 11.6M out
 Tasks: 8 (limit: 1151)
 Memory: 4.8M
 CPU: 13.324s
```


## Notes about the results

There is one difference between the Python and Go versions of the server that is significant, other than the programming language being used. The Python server forks itself into the background, something that isn't strictly necessary to do with systemd processes. The Go version of the server does no forking, so the systemd service is capable of monitoring its process directly. This may cause results to be different than they should be, but the use of memory and CPU time should be fairly accurate.


## Observations using the servers

My personal observations are the following, running both servers on a server approximately 50MS ping time away from both locations, which would make the round trip approximately 100MS:

- When running the Python version of the NVDARemote server, the delay is noticeable between the controlling computer, and the computer being controlled.
- When running the Python version of the server using [PyPy,](https://www.pypy.org/) which is a faster version of Python for longer running programs, the delay is less, better than Python and a bit more stable. I can still tell that I'm controlling a remote computer.
- When running the Go version of the NVDARemote server, the delay can still be noticed, but is less than the Python version of the server. General stability and delay between keystrokes is also improved on the Go version of the server, and sometimes, I forget that I'm actually controlling a remote computer.

I took no benchmarks of response times between sending and receiving data, but I would estimate that the Go program is at least four or five times faster than the Python program, perhaps more so. It definitely seems to use less CPU.

In comparing the two servers, keep the following in mind. Python is an interpreted language. Therefore, the program is compiled into machine code as it is executed. This compiling and reading of the program will increase CPU use and slow down the responsiveness of a program. PyPy will compile the entire Python program into machine code before it begins to execute, which makes it faster than Python for long running processes, though slightly slower in starting. I believe it was stated that PyPy is at least four times faster than Python. Go will compile the entire program into machine code before you execute it, leaving you with a binary that you will run on your computer, similar to programming languages such as C. In [one particular use case,](https://getstream.io/blog/switched-python-go/#:~:text=Go%20is%20extremely%20fast.,40%20times%20faster%20than%20Python.) it was stated that Go was forty times faster than Python.


# Bugs

Open an issue explaining what the bug is and how you encountered it. Try and be as detailed as you can, to allow the bug to be reproduced. Be detailed, or your issue will be closed if it can't be resolved properly.


# Contributing

Fork this project and submit a pull request. Please use another branch on your fork of this project if you are submitting a pull request for something. Also, keep the following guidelines in mind.

- Test your contributions before submitting them, making sure the program compiles properly.
- Remember to make use of gofmt. This will keep the formatting of the code standard for everyone.
- Try and keep your code as clean and efficient as possible.


# Final thoughts

Primarily, I am writing this program for my use, but am releasing it for anyone to utalize, should they wish.
