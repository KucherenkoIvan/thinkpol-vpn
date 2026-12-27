#!/usr/bin/env python3
"""A whole transport plugin: it passes packets through a TCP connection as they are.

It hides nothing from anybody on the way, and whoever records its first bytes can
connect with them again. It talks to ../transport-go, which says the same on the wire.

It needs grpcio, protobuf and the contract's generated code: docs/writing-a-transport.md.
"""

import asyncio
import hashlib
import itertools
import os
import sys

import grpc
from thinkpol.plugin.v1 import plugin_pb2 as pb
from thinkpol.plugin.v1 import plugin_pb2_grpc as pb_grpc


class PassThrough(pb_grpc.TransportServiceServicer):
    def __init__(self):
        self.numbers = itertools.count(1)
        self.waiting = {}  # announced connections, not yet taken by a Link call

    async def Describe(self, request, context):
        return pb.DescribeResponse(name="pass-through", version="1")

    async def Link(self, requests, context):
        """One link's whole life."""
        first = await anext(requests)
        if first.WhichOneof("link") == "dial":
            try:
                reader, writer = await asyncio.open_connection(*host_port(first.dial.address))
            except OSError as e:
                await context.abort(grpc.StatusCode.UNAVAILABLE, str(e))
            writer.write(hashlib.sha256(first.dial.credential).digest())
        elif first.accept in self.waiting:
            reader, writer = self.waiting.pop(first.accept)
        else:
            await context.abort(grpc.StatusCode.NOT_FOUND, "no such link waits")
        sending = asyncio.create_task(send(requests, writer))
        try:
            yield pb.LinkResponse()  # the link is open
            while True:
                size = await reader.readexactly(2)
                yield pb.LinkResponse(packets=[await reader.readexactly(int.from_bytes(size, "big"))])
        except (OSError, asyncio.IncompleteReadError) as e:
            await context.abort(grpc.StatusCode.UNAVAILABLE, f"the connection ended: {e}")
        finally:
            sending.cancel()
            writer.close()

    async def Listen(self, requests, context):
        """Lets the peers of its latest request in, by the hash of their credential."""
        first = await anext(requests)
        peers = {}
        answers = asyncio.Queue()

        def admit(request):
            peers.clear()
            peers.update({hashlib.sha256(p.credential).digest(): p.id for p in request.peers})

        async def connected(reader, writer):
            try:
                hello = await asyncio.wait_for(reader.readexactly(32), 10)
            except (OSError, asyncio.IncompleteReadError, asyncio.TimeoutError):
                hello = None
            if hello not in peers:
                writer.close()
                return
            number = next(self.numbers)
            self.waiting[number] = reader, writer
            answers.put_nowait(pb.ListenResponse(peer=peers[hello], link=number))
            await asyncio.sleep(10)
            if self.waiting.pop(number, None):
                writer.close()

        async def follow():
            async for request in requests:
                admit(request)
            answers.put_nowait(None)  # thinkpol is done listening

        try:
            server = await asyncio.start_server(connected, *host_port(first.address))
        except OSError as e:
            await context.abort(grpc.StatusCode.UNAVAILABLE, str(e))
        admit(first)
        answers.put_nowait(pb.ListenResponse())  # it listens
        following = asyncio.create_task(follow())
        try:
            while (answer := await answers.get()) is not None:
                yield answer
        finally:
            following.cancel()
            server.close()


async def send(requests, writer):
    """Writes thinkpol's packets to the connection, each behind its length."""
    try:
        async for request in requests:
            for packet in request.packets:
                writer.write(len(packet).to_bytes(2, "big") + packet)
            await writer.drain()
    finally:
        writer.close()  # ends the reading too


def host_port(address):
    host, _, port = address.rpartition(":")
    return host.strip("[]"), int(port)


async def main():
    if os.environ.get("THINKPOL_TRANSPORT_PLUGIN") != "1":
        sys.exit("thinkpol starts this program: see docs/writing-a-transport.md")
    # A small window, that doesn't grow: what waits in it, thinkpol can no longer drop.
    server = grpc.aio.server(options=[("grpc.http2.lookahead_bytes", 64 << 10), ("grpc.http2.bdp_probe", 0)])
    pb_grpc.add_TransportServiceServicer_to_server(PassThrough(), server)
    path = os.path.join(os.environ["PLUGIN_UNIX_SOCKET_DIR"], "transport.sock")
    server.add_insecure_port("unix:" + path)
    await server.start()
    print(f"1|1|unix|{path}|grpc", flush=True)
    # thinkpol holds the other end of standard input for as long as it lives.
    await asyncio.to_thread(sys.stdin.buffer.read)
    await server.stop(None)  # ends the calls; Link and Listen close what they opened


if __name__ == "__main__":
    asyncio.run(main())
