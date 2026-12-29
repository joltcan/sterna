# tnc-terminal.ps1 — a minimal line terminal for sterna's TNC ports, so a
# Windows station can drive the modem with nothing installed. PowerShell
# ships with Windows; nc does not.
#
#   .\tnc-terminal.ps1              # data port 8301
#   .\tnc-terminal.ps1 -Port 8300   # command port
#
# Type a line and press Enter to send it. Backspace edits. Received text prints
# as it arrives. Ctrl-C quits.
#
# What is received is not printed as it came. On the data port it is whatever
# the far station sent, and nothing authenticates that station; a console
# obeys what it is given, so an escape sequence in session data could clear
# the screen, retitle the window or overprint the transcript with words the
# operator never saw arrive. So, as `sterna connect` does with the same data:
# a control character is shown as a dot and a tab as a space. CR, LF and CRLF
# each end a line, since a bare CR is how this dialect ends one, and left as a
# carriage return it would let the next line overwrite the last. Bytes over
# 127 already show as "?", because the stream is read as ASCII.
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

# Whether the last character received was a CR, kept between reads so that a
# CRLF split across two of them is still one line end.
$script:afterCR = $false

function Format-Received([string]$text) {
    $sb = New-Object Text.StringBuilder
    foreach ($ch in $text.ToCharArray()) {
        $c = [int]$ch
        if ($c -eq 10 -and $script:afterCR) {
            $script:afterCR = $false
            continue
        }
        $script:afterCR = ($c -eq 13)
        if ($c -eq 13 -or $c -eq 10) {
            [void]$sb.Append([Environment]::NewLine)
        } elseif ($c -eq 9) {
            [void]$sb.Append(' ')
        } elseif ($c -lt 32 -or $c -eq 127) {
            [void]$sb.Append('.')
        } else {
            [void]$sb.Append($ch)
        }
    }
    $sb.ToString()
}

while ($client.Connected) {
    while ($stream.DataAvailable) {
        $n = $stream.Read($buf, 0, $buf.Length)
        if ($n -le 0) { break }
        $received = $enc.GetString($buf, 0, $n)
        Write-Host -NoNewline (Format-Received $received)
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
