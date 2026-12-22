package main

import (
	"encoding/json"
	"errors"
	"flag"
	"log"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"

	"github.com/sandertv/gophertunnel/minecraft"
	"github.com/sandertv/gophertunnel/minecraft/auth"
	"github.com/sandertv/gophertunnel/minecraft/protocol/login"
	"golang.org/x/oauth2"
)

func main() {
	local := flag.String("listen", "0.0.0.0:19132", "address your game connects to")
	remote := flag.String("remote", "", "server to forward to, host:port")
	player := flag.String("player", "", "only allow this gamertag to join")
	flag.Parse()
	if *remote == "" {
		log.Fatal("usage: ToolProxy -remote host:19132")
	}

	src := tokenSource()
	status, err := minecraft.NewForeignStatusProvider(*remote)
	if err != nil {
		log.Fatal(err)
	}
	// Join once at startup to fetch the server's resource packs, so the
	// listener can offer them to your game.
	probe, err := minecraft.Dialer{TokenSource: src, ErrorLog: slog.Default()}.Dial("raknet", *remote)
	if err != nil {
		log.Fatal("cannot join server: ", err)
	}
	packs := probe.ResourcePacks()
	_ = probe.Close()
	log.Printf("fetched %d resource pack(s)", len(packs))

	listener, err := minecraft.ListenConfig{
		StatusProvider: status,
		ResourcePacks:  packs,
		// Everyone who joins plays on your account, so allow one at a time.
		MaximumPlayers: 1,
		Allow: func(_ net.Addr, id login.IdentityData, _ login.ClientData) (string, bool) {
			if *player != "" && !strings.EqualFold(*player, id.DisplayName) {
				return "not allowed on this proxy", false
			}
			return "", true
		},
		ErrorLog:       slog.Default(),
	}.Listen("raknet", *local)
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()

	editor := newEditor()
	go editor.console()
	log.Printf("ToolProxy listening on %s -> %s", *local, *remote)
	printAddresses()

	for {
		c, err := listener.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go handle(c.(*minecraft.Conn), listener, *remote, src, editor)
	}
}

// tokenSource signs in once and caches the token in token.json.
func tokenSource() oauth2.TokenSource {
	token := new(oauth2.Token)
	data, err := os.ReadFile("token.json")
	if err != nil || json.Unmarshal(data, token) != nil {
		if token, err = auth.RequestLiveToken(); err != nil {
			log.Fatal(err)
		}
	}
	src := auth.RefreshTokenSource(token)
	fresh, err := src.Token()
	if err != nil {
		log.Fatalf("login failed (delete token.json and retry): %v", err)
	}
	data, _ = json.Marshal(fresh)
	if err := os.WriteFile("token.json", data, 0600); err != nil {
		log.Print(err)
	}
	return src
}

func handle(client *minecraft.Conn, l *minecraft.Listener, remote string, src oauth2.TokenSource, e *Editor) {
	server, err := minecraft.Dialer{
		TokenSource: src,
		ClientData:  client.ClientData(),
		ErrorLog:    slog.Default(),
	}.Dial("raknet", remote)
	if err != nil {
		log.Print("dial: ", err)
		_ = l.Disconnect(client, reason(err, "proxy could not reach the server"))
		return
	}

	var wg sync.WaitGroup
	var startErr, spawnErr error
	wg.Add(2)
	go func() { defer wg.Done(); startErr = client.StartGame(server.GameData()) }()
	go func() { defer wg.Done(); spawnErr = server.DoSpawn() }()
	wg.Wait()
	if startErr != nil || spawnErr != nil {
		log.Print("spawn: ", startErr, spawnErr)
		_ = server.Close()
		_ = l.Disconnect(client, reason(spawnErr, "spawn failed"))
		return
	}
	e.attach(client, server)

	go func() { // client -> server
		defer server.Close()
		defer l.Disconnect(client, "connection lost")
		for {
			pk, err := client.ReadPacket()
			if err != nil {
				return
			}
			e.capture(pk)
			if server.WritePacket(pk) != nil {
				return
			}
		}
	}()
	go func() { // server -> client
		defer server.Close()
		defer l.Disconnect(client, "connection lost")
		for {
			pk, err := server.ReadPacket()
			if err != nil {
				log.Print("server: ", err)
				_ = l.Disconnect(client, reason(err, "connection lost"))
				return
			}
			e.capture(pk)
			if client.WritePacket(pk) != nil {
				return
			}
		}
	}()
}

// reason returns the server's kick message if err holds one.
func reason(err error, fallback string) string {
	var disc minecraft.DisconnectError
	if errors.As(err, &disc) {
		return disc.Error()
	}
	return fallback
}

// printAddresses lists the addresses other devices can use to reach the proxy.
func printAddresses() {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return // some Android versions block this
	}
	for _, a := range addrs {
		if ip, ok := a.(*net.IPNet); ok && !ip.IP.IsLoopback() && ip.IP.To4() != nil {
			log.Printf("join from another device using: %s", ip.IP)
		}
	}
}
