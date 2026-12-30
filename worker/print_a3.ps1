# Windows PowerShell 5.1, STA. Private stdin only. No defaults, prompts or retries.
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
function Require($ok) {
    if (-not $ok) { throw 'preflight rejected' }
}
function Check-Identity {
    $neighbors = @(Get-NetNeighbor -AddressFamily IPv4 -IPAddress $device.ip)
    Require ($neighbors.Count -eq 1 -and $neighbors[0].LinkLayerAddress -eq $device.mac)
}
function Read-Status($name) {
    $req = [Net.HttpWebRequest]::Create("http://$($device.ip)/home/api/$name")
    $req.Proxy = $null
    $req.AllowAutoRedirect = $false
    $req.Timeout = 3000
    $req.ReadWriteTimeout = 3000
    $response = $req.GetResponse()
    try {
        Require ([int]$response.StatusCode -eq 200)
        $reader = [IO.StreamReader]::new($response.GetResponseStream())
        $buf = [char[]]::new(131073)
        $n = $reader.ReadBlock($buf,0,$buf.Length)
        Require ($n -lt $buf.Length)
        return [string]::new($buf,0,$n) | ConvertFrom-Json
    } finally { $response.Dispose() }
}
function Check-Stock($model,$status,$stock) {
    Require ($model.ExposingProductName -ceq 'Apeos C4571' -and $model.FinisherName -ceq 'GC')
    Require ($status.IPv4PrimaryAddress -eq $device.ip -and $status.DeviceStatus -cin 'READY','READY_SAVE')
    $trays = $stock.PaperTrays
    Require (($trays.PhysicalNum | Sort-Object) -join ',' -eq '1,2,3,4,5')
    foreach ($tray in $trays) {
        if ($tray.PhysicalNum -eq 3) {
            Require ($tray.LogicalNum -eq 3 -and $tray.MediumSize -ceq 'A3' -and
                $tray.Color -ceq 'WHITE' -and $tray.MediumType -ceq 'lightWeight' -and
                $tray.Direction -ceq 'SEF' -and $tray.Status -ceq 'READY' -and
                ($tray.Remaining -is [int] -or $tray.Remaining -is [long]) -and $tray.Remaining -ge 25)
        } else {
            Require ($tray.Status -ceq 'EMPTY' -or ($tray.Status -ceq 'READY' -and $tray.MediumSize -ceq 'A4'))
        }
    }
}
function Check-Port($port,$device) {
    Require ($port.HostAddress -ceq $device.ip)
    if ($device.PSObject.Properties['lpr']) {
        Require ($port.Protocol -eq 2 -and $port.PortNumber -eq 515 -and
            $port.Queue -ceq $device.lpr.queue -and $port.ByteCount -is [bool] -and
            $port.ByteCount -eq $device.lpr.byteCount)
    } else {
        Require ($port.Protocol -eq 1 -and $port.PortNumber -eq 9100)
    }
}
function Get-CheckedDriverPath($driver,$rows) {
    Require ($driver.Name -ceq 'FF Apeos C4570 PCL 6' -and $driver.PrinterEnvironment -ceq 'Windows x64')
    Require ([uint64]$driver.DriverVersion -eq 0x0007000000080003L) # 7.0.8.3
    # Win32_PrinterDriver uses a compound key. Version here is the driver model, not the package version.
    $key = "$($driver.Name),$($driver.MajorVersion),$($driver.PrinterEnvironment)"
    $selected = @($rows | Where-Object Name -ceq $key)
    Require ($selected.Count -eq 1 -and $selected[0].Version -eq $driver.MajorVersion -and
        $selected[0].SupportedPlatform -ceq $driver.PrinterEnvironment)
    $path = $selected[0].DriverPath
    Require ($path -match '^[A-Za-z]:\\[^:]+\\UNIDRV\.DLL$')
    return $path
}
function Check-Queue {
    $q = Get-CimInstance -Query "SELECT Name, DriverName, PortName, Local, WorkOffline FROM Win32_Printer WHERE Name='$($device.queue)'"
    Require ($q.Name -ceq $device.queue -and $q.Local -and !$q.WorkOffline -and $q.DriverName -ceq 'FF Apeos C4570 PCL 6')
    $ports = @(Get-CimInstance -Query 'SELECT Name, HostAddress, Protocol, PortNumber, Queue, ByteCount FROM Win32_TCPIPPrinterPort' |
        Where-Object Name -ceq $q.PortName)
    Require ($ports.Count -eq 1)
    Check-Port $ports[0] $device
    $drivers = @(Get-PrinterDriver -Name $q.DriverName -PrinterEnvironment 'Windows x64')
    Require ($drivers.Count -eq 1)
    $rows = @(Get-CimInstance Win32_PrinterDriver -Filter "Name LIKE 'FF Apeos C4570 PCL 6,%'" -Property Name,Version,SupportedPlatform,DriverPath)
    $path = Get-CheckedDriverPath $drivers[0] $rows
    Require ((Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash -eq $device.driver)
}

function New-TicketXml($job) {
    Require ($job.color -cin 'color','mono' -and $job.mode -cin 'a3','a3_short')
    $color = if ($job.color -ceq 'color') {'Color'} else {'Monochrome'}
    $duplex = if ($job.mode -ceq 'a3') {'OneSided'} else {'TwoSidedShortEdge'}
    return @"
<psf:PrintTicket version="1" xmlns:psf="http://schemas.microsoft.com/windows/2003/08/printing/printschemaframework"
 xmlns:psk="http://schemas.microsoft.com/windows/2003/08/printing/printschemakeywords"
 xmlns:ff="http://www.fujifilm.com/fb/2021/04/printing/printticket"
 xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">
 <psf:Feature name="psk:PageMediaSize"><psf:Option name="psk:ISOA3"/></psf:Feature>
 <psf:Feature name="psk:PageOrientation"><psf:Option name="psk:Landscape"/></psf:Feature>
 <psf:Feature name="psk:JobInputBin"><psf:Option name="ff:Tray3"/></psf:Feature>
 <psf:Feature name="psk:PageMediaType"><psf:Option name="ff:Thin"/></psf:Feature>
 <psf:Feature name="psk:PageOutputColor"><psf:Option name="psk:$color"/></psf:Feature>
 <psf:Feature name="psk:JobDuplexAllDocumentsContiguously"><psf:Option name="psk:$duplex"/></psf:Feature>
 <psf:ParameterInit name="psk:JobCopiesAllDocuments"><psf:Value xsi:type="xsd:integer">1</psf:Value></psf:ParameterInit>
</psf:PrintTicket>
"@
}
function QName($node) {
    $parts = $node.GetAttribute('name').Split(':')
    Require ($parts.Length -eq 2)
    return $node.GetNamespaceOfPrefix($parts[0]) + '|' + $parts[1]
}
function Check-Ticket([xml]$expected,[xml]$actual) {
    $ns = [Xml.XmlNamespaceManager]::new($actual.NameTable)
    $ns.AddNamespace('f',$expected.DocumentElement.NamespaceURI)
    foreach ($field in $expected.DocumentElement.ChildNodes) {
        $nodes = @($actual.SelectNodes("/f:PrintTicket/f:$($field.LocalName)",$ns) |
            Where-Object { (QName $_) -ceq (QName $field) })
        Require ($nodes.Count -eq 1)
        if ($field.LocalName -eq 'Feature') {
            $options = $nodes[0].SelectNodes('f:Option',$ns)
            Require ($options.Count -eq 1 -and (QName $options[0]) -ceq (QName $field.FirstChild))
        } else {
            $copies = $nodes[0].SelectNodes('f:Value',$ns)
            Require ($copies.Count -eq 1 -and $copies[0].InnerText -ceq '1')
        }
    }
}

function Render-Pages($stream,$job) {
    Add-Type -AssemblyName System.Runtime.WindowsRuntime
    $pdfType = [Windows.Data.Pdf.PdfDocument,Windows.Data.Pdf,ContentType=WindowsRuntime]
    $random = [IO.WindowsRuntimeStreamExtensions]::AsRandomAccessStream($stream)
    $asTask = [System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
        $_.Name -eq 'AsTask' -and $_.IsGenericMethodDefinition -and
        $_.GetGenericArguments().Length -eq 1 -and $_.GetParameters().Length -eq 1 -and
        $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation`1'
    }
    $task = $asTask.MakeGenericMethod($pdfType).Invoke($null,@($pdfType::LoadFromStreamAsync($random)))
    $pdf = $task.GetAwaiter().GetResult()
    Require ($pdf.PageCount -eq $job.pages -and !$pdf.IsPasswordProtected)
    $doc = [Windows.Documents.FixedDocument]::new()
    for ($i=0; $i -lt $job.pages; $i++) {
        $page = $pdf.GetPage($i)
        $dest = [IO.MemoryStream]::new()
        try {
            Require ([Math]::Abs($page.Size.Width-420*96/25.4) -lt 2 -and
                     [Math]::Abs($page.Size.Height-297*96/25.4) -lt 2)
            $opts = [Windows.Data.Pdf.PdfPageRenderOptions,Windows.Data.Pdf,ContentType=WindowsRuntime]::new()
            $opts.DestinationWidth = 2480
            $opts.DestinationHeight = 1754
            $imageStream = [IO.WindowsRuntimeStreamExtensions]::AsRandomAccessStream($dest)
            $render = $page.RenderToStreamAsync($imageStream,$opts)
            $asActionTask = [System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
                $_.Name -eq 'AsTask' -and -not $_.IsGenericMethod -and
                $_.GetParameters().Length -eq 1 -and
                $_.GetParameters()[0].ParameterType.FullName -eq 'Windows.Foundation.IAsyncAction'
            }
            Require (@($asActionTask).Count -eq 1)
            $renderTask = $asActionTask.Invoke($null,@($render))
            [void]$renderTask.GetAwaiter().GetResult()
            $dest.Position = 0
            $bitmap = [Windows.Media.Imaging.BitmapImage]::new()
            $bitmap.BeginInit()
            $bitmap.CacheOption = 'OnLoad'
            $bitmap.StreamSource = $dest
            $bitmap.EndInit()
            $bitmap.Freeze()
            $image = [Windows.Controls.Image]::new()
            $image.Source = $bitmap
            $fixed = [Windows.Documents.FixedPage]::new()
            $image.Width = $fixed.Width = 420*96/25.4
            $image.Height = $fixed.Height = 297*96/25.4
            [void]$fixed.Children.Add($image)
            $content = [Windows.Documents.PageContent]::new()
            ([Windows.Markup.IAddChild]$content).AddChild($fixed)
            [void]$doc.Pages.Add($content)
        } finally { $page.Dispose(); $dest.Dispose() }
    }
    $ref = [Windows.Documents.DocumentReference]::new()
    $ref.SetDocument($doc)
    $sequence = [Windows.Documents.FixedDocumentSequence]::new()
    $sequence.References.Add($ref)
    return $sequence
}

function Invoke-ApprovedPrint {
    $exitCode = 20
    try {
        $stdin = [Console]::OpenStandardInput()
        $header = [Text.StringBuilder]::new()
        while (($b=$stdin.ReadByte()) -ne 10) {
            Require ($b -ge 32 -and $b -lt 127 -and $header.Length -lt 8192)
            [void]$header.Append([char]$b)
        }
        $request = $header.ToString() | ConvertFrom-Json
        $job = $request.job
        $device = $request.device
        Require ($device.host -ceq $env:COMPUTERNAME -and $device.queue -cmatch '^[A-Za-z0-9 -]{1,100}$')
        Require ($job.pages -ge 1 -and $job.pages -le 12 -and $job.tool -ceq 'print-a3-v1')
        Require ($job.expiresAt -le $device.validUntil -and $job.expiresAt -gt [DateTimeOffset]::UtcNow.ToUnixTimeSeconds())
        $stream = [IO.MemoryStream]::new()
        $stdin.CopyTo($stream)
        Require ($stream.Length -le 8MB)
        $stream.Position = 0
        Require ((Get-FileHash -InputStream $stream -Algorithm SHA256).Hash -eq $job.sha256)
        $stream.Position = 0
        Add-Type -AssemblyName PresentationFramework,PresentationCore,ReachFramework,System.Printing
        $pages = Render-Pages $stream $job
        $xml = New-TicketXml $job
        $ticket = [System.Printing.PrintTicket]::new([IO.MemoryStream]::new([Text.Encoding]::UTF8.GetBytes($xml)))
        Check-Queue
        $server = [System.Printing.LocalPrintServer]::new()
        $queue = $server.GetPrintQueue($device.queue,[string[]]@('Name','QueuePort','QueueDriver'))
        $validation = $queue.MergeAndValidatePrintTicket([System.Printing.PrintTicket]::new(),$ticket,'JobScope')
        Require ($validation.ConflictStatus.ToString() -ceq 'NoConflict')
        $validated = $validation.ValidatedPrintTicket
        $actual = [xml]::new()
        $actual.Load($validated.GetXmlStream())
        Check-Ticket $xml $actual
        Check-Identity
        Check-Stock (Read-Status 'home-display-model') (Read-Status 'about') (Read-Status 'paper-tray')
        Check-Identity
        Check-Queue
        $writer = [System.Printing.PrintQueue]::CreateXpsDocumentWriter($queue)
        Require ($job.expiresAt -gt [DateTimeOffset]::UtcNow.ToUnixTimeSeconds())
        $exitCode = 21 # From here any failure, including driver timeout, is unknown.
        $writer.Write($pages,$validated)
        exit 0
    } catch { exit $exitCode }
}
if ($MyInvocation.InvocationName -ne '.') { Invoke-ApprovedPrint }
