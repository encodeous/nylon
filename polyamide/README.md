# Polyamide

Packet transports between Nylon peers.

- The core owns TUN I/O and routing.
- Transports own sockets, encryption, and peer state.
- The WireGuard transport is in
  [polyamide-wireguard-go](https://github.com/encodeous/polyamide-wireguard-go).

## Terminology

Packets move between three places:

| | | |
|---|---|---|
| **L** | link | A transport path to a neighbour peer (`Link`: peer + endpoint). |
| **M** | mesh | This node's Nylon routing: route tables, TTL, next-hop choice. |
| **T** | TUN | This node's TUN interface, where the OS reads and writes packets. |

Each hop crosses one boundary:

| Hop | What happens | API |
|---|---|---|
| **L2M** | A transport hands a decrypted packet from a peer to the mesh. | `Hooks.NewL2MHandler`, `L2MHandler.Handle` |
| **M2L** | The mesh hands a packet to a transport to encrypt and send. | `M2LBatch` → `M2LSubmitter.Submit` |
| **T2M** | A packet the OS wrote to the TUN enters the mesh. | `T2MReader.Read` |
| **M2T** | The mesh writes a packet for this node to the TUN. | `M2TBatch.Write` |

A node does one of these paths with each packet:

| Path | Hops | |
|---|---|---|
| **T2L** | T2M, M2L | originate: user sends packet from this node |
| **L2T** | L2M, M2T | terminate: this node receives (also TTL-expired and exit traffic) |
| **L2L** | L2M, M2L | transit: this node relays |
| **T2T** | T2M, M2T | an exit route back to this node |

Control messages (routing updates, probes) travel separately through `Hooks.Control`
and `Transport.SendControl`.

L2M, M2L, T2M and M2T specify the direction data travels.

Runtime:

- `core.Runtime` supplies transports and a TUN device.
- `Runtime.LinksForNeighbour` supplies links across registered transport instances.
- Routes select a neighbour. Link selection chooses the peer and native endpoint.
- YAML configuration uses WireGuard.

See [api.go](api.go) for the interfaces, [packet.go](packet.go) for packet helpers, and
[m2l_batch.go](m2l_batch.go) and [tun.go](tun.go) for per-goroutine buffers.
