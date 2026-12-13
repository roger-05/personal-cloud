# Remote access with Tailscale or WireGuard

Both tools create a private, encrypted network between your devices and the server. Personal Cloud is then reachable from anywhere, but only by your own devices, and the web port (3000) is never opened to the internet. Inside the tunnel the app uses plain `http://`; the tunnel itself provides the encryption.

## Which one to choose

| | Tailscale | WireGuard |
|---|---|---|
| Account needed | Yes (free, sign in with Google, Microsoft or GitHub) | No |
| Router changes | None | Forward one UDP port to the server |
| Needs a public address | No | Yes (fixed IP or a dynamic DNS name) |
| Setup effort | About 5 minutes | About 20 minutes |
| Keys and devices managed by | Tailscale's admin page | You, in a text file |

If you are unsure, choose Tailscale.

## Option A: Tailscale

1. Create an account at [tailscale.com](https://tailscale.com).
2. On the server, install it and sign in:
   ```
   curl -fsSL https://tailscale.com/install.sh | sh
   sudo tailscale up
   ```
3. Install the Tailscale app on each phone or computer you want to use, and sign in with the same account.
4. On the server, run `./install.sh` and choose **3**. The installer proposes the server's Tailscale address (the same one `tailscale ip -4` prints).
5. On a connected device, open `http://100.x.y.z:3000` (use the address from step 4).

To use a name instead of the number, enable MagicDNS in the Tailscale admin page and enter `http://SERVER-NAME.YOUR-TAILNET.ts.net:3000` when the installer asks for "another address".

## Option B: WireGuard

These steps assume a Linux server. The example uses the private network `10.8.0.0/24`: the server is `10.8.0.1` and the first device is `10.8.0.2`.

**1. Install WireGuard on the server.**
```
sudo apt install wireguard          # Debian, Ubuntu
sudo pacman -S wireguard-tools      # Arch
```

**2. Create the server's keys.**
```
cd /etc/wireguard && umask 077
wg genkey | sudo tee server.key | wg pubkey | sudo tee server.pub
```

**3. Create the server configuration** `/etc/wireguard/wg0.conf`:
```
[Interface]
Address = 10.8.0.1/24
ListenPort = 51820
PrivateKey = <contents of server.key>

[Peer]
# phone
PublicKey = <the phone's public key>
AllowedIPs = 10.8.0.2/32
```
Add one `[Peer]` block for every device, each with its own address (`10.8.0.3/32`, and so on).

**4. Create the device's keys and configuration.** On a phone, the WireGuard app can generate its own keys. On a computer, run the same `wg genkey` command as in step 2. The device configuration is:
```
[Interface]
Address = 10.8.0.2/32
PrivateKey = <the device's private key>

[Peer]
PublicKey = <contents of server.pub>
Endpoint = YOUR-PUBLIC-ADDRESS:51820
AllowedIPs = 10.8.0.1/32
PersistentKeepalive = 25
```
`AllowedIPs = 10.8.0.1/32` sends only traffic for the server through the tunnel; the rest of the device's internet traffic is unaffected. To load a configuration onto a phone, install `qrencode`, run `qrencode -t ansiutf8 < phone.conf`, and scan the code with the WireGuard app. The file contains a private key, so delete it afterwards.

**5. Open the port.** In your router, forward **UDP 51820** to the server. If the server uses `ufw`, run `sudo ufw allow 51820/udp`. Do not forward port 3000.

**6. Start the tunnel and check it.**
```
sudo systemctl enable --now wg-quick@wg0
sudo wg show
```
After a device connects, `wg show` lists a recent "latest handshake" for it. From the device, `ping 10.8.0.1` should answer.

**7. Install Personal Cloud.** Run `./install.sh` and choose **4**. The installer proposes the server's WireGuard address (`ip -4 addr show type wireguard` prints it). Then open `http://10.8.0.1:3000` on a connected device.

**8. Start order.** Personal Cloud listens on the WireGuard address, so the tunnel must be up before Docker starts. Run `sudo systemctl edit docker` and add:
```
[Unit]
Wants=wg-quick@wg0.service
After=wg-quick@wg0.service
```

To remove a device, delete its `[Peer]` block and run `sudo systemctl restart wg-quick@wg0`.

## Desktop sync client

`pcsync` refuses plain `http://` to a remote address by default. Inside a Tailscale or WireGuard tunnel the connection is encrypted, so the override is appropriate:

```
pcsync login --server http://10.8.0.1:3000 --folder ~/PersonalCloud --allow-insecure
```

Use the same address you use in the browser.

## Changing an existing installation

The installer does not run again once `.env` exists. Edit `.env` instead, then run `docker compose up -d`:

```
FRONTEND_BIND=10.8.0.1                 # the Tailscale or WireGuard address of the server
APP_ORIGIN=http://10.8.0.1:3000
APP_ALLOWED_ORIGINS=http://localhost:3000
COOKIE_SECURE=false
```

## Troubleshooting

| Problem | Likely cause and remedy |
|---|---|
| The page does not load | The device is not connected to the tunnel. Check the Tailscale or WireGuard app first. |
| Signing in fails or the Admin page reports a blocked request | The address you typed is not `APP_ORIGIN`. Add it to `APP_ALLOWED_ORIGINS` and run `docker compose up -d`. |
| WireGuard: no "latest handshake" | Check the `Endpoint`, that UDP 51820 is forwarded and allowed in the firewall, and that both public keys are in the right files. |
| WireGuard: it works until the server restarts | The tunnel started after Docker. Apply step 8. |
| Works on Wi-Fi but not on mobile data (WireGuard) | The `Endpoint` is a private address. It must be the server's public address or dynamic DNS name. |
