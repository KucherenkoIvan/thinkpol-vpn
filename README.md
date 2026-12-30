# thinkpol-vpn

[![Go Reference](https://pkg.go.dev/badge/github.com/KucherenkoIvan/thinkpol-vpn.svg)](https://pkg.go.dev/github.com/KucherenkoIvan/thinkpol-vpn)

A private network for your own people: yourself, your family, your friends. Your computers, phones and rented servers reach each other by name wherever they are, and their internet traffic can leave through a machine of yours. It also copes with networks where VPNs are blocked.

![The admin's canvas in the browser. Lines join a laptop, a desktop and a file server to two servers, and those to the internet. Two sites leave by one server, everything else by the other.](docs/images/canvas.png)

One person, the **admin**, sets the network up and should be at home on a Linux command line. The admin draws it on a canvas in the browser. Everybody else is a **member** and uses an app: there is one for macOS, Windows and Linux, and one for Android. They open a link and read six digits to the admin, who lets them in. thinkpol calls such a network a **space**, each machine in it a **node**, and a server that lets its traffic out to the internet an **exit**.

<img src="docs/images/desktop-app.png" width="320" alt="The desktop app on a Mac, connected: the exit in use, what goes through the tunnel, two servers with their response times, and the kill switch.">

## Why you might pick it

- **No company in between.** There is no account to sign in to, and the project runs no servers. The settings of the space are made and signed on the admin's own computer. The private keys that encrypt traffic between two machines are made on those machines and stay there.
- **Two homes connect directly.** That works with no server at all, if public helpers may [introduce them](#without-a-server). Some home routers don't allow it.
- **Several machines in a row.** Internet traffic can pass through one server and leave by another, so that no single one sees both your public address and the sites you visit.
- **The way machines connect can be swapped.** Some kinds of link are easy to recognise and one is made to look like ordinary web traffic, as the [table below](#what-it-hides-and-what-it-doesnt) says. Between Linux machines, a kind of link can also be [a program of your own](docs/writing-a-transport.md).

Plain [WireGuard](https://www.wireguard.com), which thinkpol uses for its encryption, leaves handing out keys and settings to you. [Tailscale](https://tailscale.com) does that through a service that its company runs and that you sign in to, and here the admin's computer does it.

## How far it is

Early and little used. Nobody from outside has reviewed its security. The formats and commands change without notice, and then all machines of a space have to be updated together. There are no files to download yet, so you build it yourself.

Don't rely on it where being found out would harm you. In some countries it is forbidden to run or to use such a network. Find out first.

## What it hides, and what it doesn't

Traffic between two nodes is encrypted from end to end with WireGuard, and servers in between can't read it. WireGuard's own packets are easy to recognise, so they travel inside a second, encrypted connection, the **link**. The admin chooses the kind for each link:

| Link | What somebody watching the network can tell |
|---|---|
| `reality` | It is meant to look like ordinary HTTPS to a well-known website. Whoever connects without the key is passed on to that site. The server's address, the times and the amounts of data stay visible, and somebody who looks closely may still recognise it. |
| `udp` | No disguise. The content is encrypted, but the traffic can be told to be a VPN. |
| `p2p` | The same as `udp`, but straight between two machines behind home routers. Each learns the other's public address and its addresses at home. |

Who learns what:

| Who | Learns |
|---|---|
| The first server | Your address, when you are connected, and how much you send. |
| A server in the middle | Sizes and times of encrypted packets, and between which nodes they go. It has ids for them, no names. |
| The last server | Which sites you visit, that the visits come from one device, and whatever you send unencrypted. It asks public DNS resolvers for the sites' names, unencrypted. |
| The sites | The last server's address in place of yours. |
| Programs on your device | That a VPN is on. |

If one server is both the first and the last, it learns both. This is no anonymity network: somebody who watches both ends can match the traffic by time and size.

What goes through the space is decided by the admin's rules and the member's own choice. The rest leaves your device as it would without thinkpol. On a computer, the **kill switch** stops internet traffic while the connection to the space is down. It is on when a computer joins with its internet traffic going through the space, and its member can turn it off. Android has a setting of its own for this.

There are known gaps. Some traffic gets past the kill switch while the computer starts, and other firewall software, or containers and virtual machines with a network card of their own, can get around it. On macOS, and sometimes on Windows, a route set by another program or by the local network can carry traffic between two nodes outside the tunnel, unencrypted. All of them are in [the list of known gaps](RESIDUAL-RISKS.md).

## Without a server

Two machines at home can find each other through public STUN servers, which tell a machine its public address, and public Nostr relays, which carry short encrypted notes between the two. Both are run by strangers. They see your machines' addresses, the Nostr relays also see which two belong together, and the notes can be recognised as thinkpol's. Both are off until the admin turns them on, and are used when two machines can't reach each other through a server of the space, or it has none. A STUN server is also asked when none of the space's servers can tell a machine its public address, as when the only one is in the same home. This doesn't work on networks that block UDP between homes, nor with some pairs of home routers.

## What it runs on

| System | As |
|---|---|
| Linux with systemd, x86-64 or arm64 | a member's computer or a server |
| macOS | a member's computer |
| Windows 11, x86-64 | a member's computer |
| Android 13 or later, arm64 | a member's phone |

Only Linux can accept `reality` and `udp` links, or let the space's traffic out to the internet. The desktop app needs macOS 14, Windows 11, or Ubuntu 24.04 on x86-64, or later. Other Linux systems have the command line. There is no iOS app.

## Try it

You need Git, `make` and [Go](https://go.dev/dl/) 1.21 or later, which downloads the newer version that the project is built with.

The best first look is the admin app with an example space. It keeps the example in a temporary folder and changes no settings of your computer. Building it also needs Node.js and downloads packages:

```sh
git clone https://github.com/KucherenkoIvan/thinkpol-admin
cd thinkpol-admin
make play
```

This repository has the program that runs on every node, `thinkpol`. Building it changes no settings either:

```sh
git clone https://github.com/KucherenkoIvan/thinkpol-vpn
cd thinkpol-vpn
make build
bin/thinkpol help
```

With Docker you can watch two devices and a server connect, in one container that is cut off from your network. The first run takes some minutes:

```sh
make lab-gotest PKG=./lab RUN='^TestM0$'
```

For a real space, install the service, then follow the [guide of the admin app](https://github.com/KucherenkoIvan/thinkpol-admin/blob/master/docs/guide.md). From then on the service changes the computer's routes, DNS settings and firewall while it is connected:

```sh
sudo bin/thinkpol service install -user "$USER"   # Linux and macOS
sudo /usr/local/bin/thinkpol service uninstall      # takes it out again; keys and settings stay
```

## How it is put together

| Repository | |
|---|---|
| **thinkpol-vpn** | the service on every node, its command line, and the formats the others share |
| [thinkpol-admin](https://github.com/KucherenkoIvan/thinkpol-admin) | the admin's app: draw the space, let machines in, set servers up |
| [thinkpol-tray](https://github.com/KucherenkoIvan/thinkpol-tray) | the members' app for macOS, Windows and Linux |
| [thinkpol-android](https://github.com/KucherenkoIvan/thinkpol-android) | the members' app for Android |
| [go-kernel](https://github.com/KucherenkoIvan/go-kernel) | Go building blocks that the service and the admin's app use; useful without them |

The admin's app describes the whole space in one signed file, the **map**. Nodes pass newer maps on to each other whole, but each can open only its own part. The network keeps running while the admin's app is closed.

In this repository, `internal/dataplane` moves the packets, `internal/agent` is the service around it, and `cmd/thinkpol` the command line. The folders at the top are packages that other programs import. `lab` tests whole networks inside a container.

## Docs

- [How it works, and why](DESIGN.md): the design, with an index of what to read for what
- [Known gaps](RESIDUAL-RISKS.md): what it doesn't hold, when, and why
- [Running a space by hand](docs/runbook-by-hand.md), without the admin's app: files, servers, updates, and what to do when something is wrong
- [Writing a transport](docs/writing-a-transport.md): a kind of link of your own, in any language with gRPC
- [The lab](lab/README.md)
- [Go packages](https://pkg.go.dev/github.com/KucherenkoIvan/thinkpol-vpn)

## Problems

Something doesn't work: [open an issue](https://github.com/KucherenkoIvan/thinkpol-vpn/issues). A security hole: [report it privately](SECURITY.md). To change something: [CONTRIBUTING.md](CONTRIBUTING.md).

## Licence

[MIT](LICENSE)
