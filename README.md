# ToolProxy: Bedrock proxy with NBT editor

<div align="center">
  <a href="https://github.com/HollowKnightttt/toolproxy-for-mcpe">
    <img src="https://raw.githubusercontent.com/HollowKnightttt/toolproxy-for-mcpe/refs/heads/main/icon.png" alt="Logo" width="80" height="80">
  </a>
</div>
Needs Go 1.24+ and a Microsoft account that owns Minecraft.

    go mod tidy
    go mod init
    go run . -remote your.server.ip:19132

1. Open the sign-in link printed on first run.
2. In Minecraft, add a server with this computer's IP and port 19132 (127.0.0.1 on the same PC).
3. Type commands in the proxy terminal:

       list
       show item:0:0
       set item:0:0 display.Name string My Sword
       push item:0:0 client

`display` must already exist. If not: `set item:0:0 display compound`.

## Fastmine

`fastmine on` (Haste II), `fastmine on 3`, or `fastmine off`. Run it again after death or rejoining if it disappears. Servers that check mining speed may undo broken blocks or kick you.

## Enchant

`enchant 1 sharpness 100` enchants the item in hotbar slot 1 (any item, levels up to 32767). Names are in `editor.go`; numbers work too.

This is **visual only**: the server does not get the enchantment, so it gives no real damage or mining bonus and may disappear when the item moves.

## If an item is missing or wrong

Switch to another hotbar slot and back, so the proxy sees what you are holding now.

## Resource packs

Packs are fetched when the proxy starts. Restart it if the server's packs change.

## Devices

Run the proxy on one device, then join from any Bedrock device on the same Wi-Fi: Servers > Add Server, using the address the proxy prints and port 19132.

- Windows: `go build`, then `.\ToolProxy.exe -remote host:19132`. Allow it through the firewall on private networks.
- macOS: `go build`, then `./ToolProxy -remote host:19132`.
- Android: in Termux, `pkg install golang`, then build and run as on macOS. Join with 127.0.0.1 on the same phone, and keep Termux running in the background.
- iPhone/iPad: can join, but cannot run the proxy.

If port 19132 is busy, add `-listen 0.0.0.0:19133` and join on 19133.

Add `-player YourGamertag` so nobody else on the network can use your account.

## Limits

- `push client` only changes what you see. The server still owns your inventory and can overwrite it.
- `push server` sends the packet, but most servers ignore or reject it, especially for items. It can get you kicked.
- Block entities appear after the server sends an update for them (e.g. editing a sign), not from initial chunk loading.
- `token.json` holds your login. Never share it.
- gophertunnel supports the latest Bedrock version only. Run `go get -u github.com/sandertv/gophertunnel` after game updates.
- Use it on your own server or where proxies are allowed.
