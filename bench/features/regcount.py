#!/usr/bin/env python3
"""Count the requests in a registry:2 access log (stdin), print one line of key=value pairs. Python 3, stdlib only.
usage: docker logs REGISTRY_CONTAINER 2>&1 | tail -n +N | regcount.py

Keys: blob_get blob_head blob_post (all POSTs on .../blobs/uploads) blob_mount (POST ...uploads/?mount=... answered 201: a successful mount, no blob bytes move)
blob_patch blob_put blob_up (= blob_post - blob_mount + blob_patch + blob_put: real upload operations; a mount that was refused (202) falls back to an upload and counts) man_get man_head man_put other. Lines that are not access-log request lines are ignored.
A request line looks like:  1.2.3.4 - - [date] "PUT /v2/gate/x/manifests/latest HTTP/1.1" 201 0 "" "go-containerregistry/..."."""
import re
import sys

RX = re.compile(r'"(GET|HEAD|POST|PATCH|PUT|DELETE) (\S+) HTTP/[\d.]+" (\d{3})')
KEYS = ["blob_get", "blob_head", "blob_post", "blob_mount", "blob_patch", "blob_put", "blob_up", "man_get", "man_head", "man_put", "other"]


def count(lines):
    c = dict.fromkeys(KEYS, 0)
    for line in lines:
        m = RX.search(line)
        if not m:
            continue
        meth, url, st = m.group(1), m.group(2), m.group(3)
        if "/blobs/uploads" in url:
            if meth == "POST":
                c["blob_post"] += 1
                if "mount=" in url and st == "201":
                    c["blob_mount"] += 1      # successful mount: no upload
                else:
                    c["blob_up"] += 1
            elif meth == "PATCH":
                c["blob_patch"] += 1
                c["blob_up"] += 1
            elif meth == "PUT":
                c["blob_put"] += 1
                c["blob_up"] += 1
            else:
                c["other"] += 1
        elif "/blobs/" in url:
            if meth == "GET":
                c["blob_get"] += 1
            elif meth == "HEAD":
                c["blob_head"] += 1
            else:
                c["other"] += 1
        elif "/manifests/" in url:
            if meth == "GET":
                c["man_get"] += 1
            elif meth == "HEAD":
                c["man_head"] += 1
            elif meth == "PUT":
                c["man_put"] += 1
            else:
                c["other"] += 1
        elif url.startswith("/v2/") and url.rstrip("/") == "/v2":
            pass  # the /v2/ ping
        else:
            c["other"] += 1
    return c


def format_counts(c):
    return ",".join("%s=%d" % (k, c[k]) for k in KEYS)


def main():
    print(format_counts(count(sys.stdin)))
    return 0


if __name__ == "__main__":
    sys.exit(main())
