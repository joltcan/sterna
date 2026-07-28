# tnc-terminal.ps1 — a minimal line terminal for sterna's TNC ports, so a
# Windows station can drive the modem with nothing installed. PowerShell
# ships with Windows; nc does not.
#
#   .\tnc-terminal.ps1              # data port 8301
#   .\tnc-terminal.ps1 -Port 8300   # command port
#
# Type a line and press Enter to send it. Backspace edits. Received bytes print
# as they arrive. Ctrl-C quits.
#
# Lines are terminated with a bare CR, which is what the dialect specifies —
# never CRLF. Clients split their read buffer on CR, so a trailing LF becomes
# the first byte of the next command. sterna tolerates LF inbound, but other
# modems do not, so this sends what the protocol actually asks for.
param(
    [int]$Port = 8301,
    [string]$Address = '127.0.0.1'
)

$client = [Net.Sockets.TcpClient]::new($Address, $Port)
$stream = $client.GetStream()
$enc = [Text.Encoding]::ASCII
$buf = New-Object byte[] 4096
$line = ''
Write-Host "connected to ${Address}:${Port} - type a line, Enter sends, Ctrl-C quits"

while ($client.Connected) {
    while ($stream.DataAvailable) {
        $n = $stream.Read($buf, 0, $buf.Length)
        if ($n -le 0) { break }
        Write-Host -NoNewline $enc.GetString($buf, 0, $n)
    }
    while ([console]::KeyAvailable) {
        $k = [console]::ReadKey($true)
        if ($k.Key -eq 'Enter') {
            $data = $enc.GetBytes($line + "`r")
            $stream.Write($data, 0, $data.Length)
            Write-Host ''
            $line = ''
        } elseif ($k.Key -eq 'Backspace') {
            if ($line.Length -gt 0) {
                $line = $line.Substring(0, $line.Length - 1)
                Write-Host -NoNewline "`b `b"
            }
        } else {
            $line += $k.KeyChar
            Write-Host -NoNewline $k.KeyChar
        }
    }
    Start-Sleep -Milliseconds 50
}
Write-Host 'connection closed'
