FROM scratch
COPY --chmod=4755 suid.bin /bin/suid.bin
COPY --chmod=2755 sgid.bin /bin/sgid.bin
COPY --chmod=1777 shared /shared
COPY --chmod=000 locked.txt /etc/locked.txt
COPY --chmod=0640 --chown=1000:1000 plain.txt /etc/plain.txt
