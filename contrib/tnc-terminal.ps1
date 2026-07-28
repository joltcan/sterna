# tnc-terminal.ps1 — a minimal line terminal for sterna's TNC ports, so a
# Windows station can drive the modem with nothing installed. PowerShell
# ships with Windows; nc does not.
#
#   .\tnc-terminal.ps1              # data port 8301
#   .\tnc-terminal.ps1 -Port 8300   # command port
#
# Type a line and press Enter to send it (CRLF). Received bytes print as they
# arrive. Ctrl-C quits.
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
            $data = $enc.GetBytes($line + "`r`n")
            $stream.Write($data, 0, $data.Length)
            Write-Host ''
            $line = ''
        } else {
            $line += $k.KeyChar
            Write-Host -NoNewline $k.KeyChar
        }
    }
    Start-Sleep -Milliseconds 50
}
Write-Host 'connection closed'
