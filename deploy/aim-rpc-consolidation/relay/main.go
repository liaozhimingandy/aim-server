// AIM RPC 端口中继（仅用于 Docker Desktop on Windows 的宿主访问）
//
// 背景：Docker Desktop 的 host 网络容器只能被"同一 Docker VM 内的其它容器"访问，
//       Windows 宿主（aim-api / msggateway / msgtransfer / push 运行在宿主）无法直连。
//       Kafka 的 advertised listener 固定为 127.0.0.1:19194，RPC 又必须能与 Kafka 通信，
//       所以 RPC 只能跑在 host 网络；宿主的访问由本中继容器通过发布端口补上。
//
// 中继不做任何协议处理，纯 TCP 双向转发，端口一一对应，RPC 端口与接口完全不变。
package main

import (
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync/atomic"
)

func main() {
	backend := os.Getenv("AIM_RPC_BACKEND")
	portsEnv := os.Getenv("AIM_RPC_PORTS")
	if backend == "" || portsEnv == "" {
		log.Fatal("AIM_RPC_BACKEND and AIM_RPC_PORTS are required")
	}

	var connCount int64
	for _, p := range strings.Split(portsEnv, ",") {
		port := strings.TrimSpace(p)
		if port == "" {
			continue
		}
		addr := "0.0.0.0:" + port
		backendAddr := backend + ":" + port
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			log.Fatalf("listen %s failed: %v", addr, err)
		}
		log.Printf("relay listening on %s -> %s", addr, backendAddr)
		go func(ln net.Listener, backendAddr string) {
			for {
				conn, err := ln.Accept()
				if err != nil {
					log.Printf("accept error: %v", err)
					continue
				}
				go func(c net.Conn) {
					defer c.Close()
					up, err := net.Dial("tcp", backendAddr)
					if err != nil {
						log.Printf("dial %s failed: %v", backendAddr, err)
						return
					}
					defer up.Close()
					n := atomic.AddInt64(&connCount, 1)
					if n%100 == 1 {
						log.Printf("relayed connection #%d %s <-> %s", n, c.RemoteAddr(), backendAddr)
					}
					go func() { _, _ = io.Copy(up, c) }()
					_, _ = io.Copy(c, up)
				}(conn)
			}
		}(ln, backendAddr)
	}
	select {}
}
