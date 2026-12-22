import json
from pathlib import Path
import socket
import struct
import time

sock = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
sock.bind(("attachment", 0))
Path("/out/observer-ready").touch()
with open("/out/tcp179.jsonl", "w", buffering=1) as output:
    while True:
        frame = sock.recv(65535)
        kind = int.from_bytes(frame[12:14], "big")
        if kind == 0x0800 and len(frame) >= 54 and frame[23] == 6:
            offset = 14 + (frame[14] & 15) * 4
            source = socket.inet_ntop(socket.AF_INET, frame[26:30])
            target = socket.inet_ntop(socket.AF_INET, frame[30:34])
        elif kind == 0x86DD and len(frame) >= 74 and frame[20] == 6:
            offset = 54
            source = socket.inet_ntop(socket.AF_INET6, frame[22:38])
            target = socket.inet_ntop(socket.AF_INET6, frame[38:54])
        else:
            continue
        source_port, target_port = struct.unpack("!HH", frame[offset:offset + 4])
        if 179 not in (source_port, target_port):
            continue
        output.write(json.dumps({"time": time.time(),
                                 "phase": Path("/out/phase.txt").read_text().strip(),
                                 "source": source, "target": target,
                                 "sourcePort": source_port, "targetPort": target_port,
                                 "flags": frame[offset + 13]}) + "\n")
