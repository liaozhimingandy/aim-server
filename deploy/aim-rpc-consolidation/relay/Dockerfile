FROM alpine:latest
COPY relay /usr/local/bin/relay
RUN chmod +x /usr/local/bin/relay
ENV AIM_RPC_BACKEND=192.168.65.3 \
    AIM_RPC_PORTS=10402,10403,10404,10405,10406,10407,10408
ENTRYPOINT ["/usr/local/bin/relay"]
