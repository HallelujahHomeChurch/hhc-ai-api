# Only dot-source pure validation functions. No Windows APIs or network access.
. (Join-Path $PSScriptRoot 'print_a3.ps1')
function Rejected([scriptblock]$test) {
    try { & $test } catch { return }
    throw 'unsafe input accepted'
}
foreach ($color in 'mono','color') {
    foreach ($mode in 'a3','a3_short') {
        $xml = New-TicketXml @{mode=$mode; color=$color}
        Check-Ticket $xml $xml
        Require ($xml.Contains('TwoSidedShortEdge') -eq ($mode -eq 'a3_short'))
        Require ($xml.Contains('Monochrome') -eq ($color -eq 'mono'))
        Rejected { Check-Ticket $xml ($xml.Replace('Tray3','Tray2')) }
        Rejected { Check-Ticket $xml ($xml.Replace('ff:Thin','psk:Thin')) }
        Rejected { Check-Ticket $xml ($xml.Replace('>1<','>2<')) }
    }
}
Rejected { New-TicketXml @{mode='set'; color='color'} }
$raw = [pscustomobject]@{ip='192.0.2.1'}
$lpr = [pscustomobject]@{ip=$raw.ip; lpr=@{queue='test'; byteCount=$false}}
$port = @{HostAddress=$raw.ip; Protocol=1; PortNumber=9100}
Check-Port $port $raw
Rejected { Check-Port $port $lpr }
$port = @{HostAddress=$raw.ip; Protocol=2; PortNumber=515; Queue='test'; ByteCount=$false}
Check-Port $port $lpr
Rejected { Check-Port $port $raw }
foreach ($bad in @{HostAddress='192.0.2.2'; Protocol=1; PortNumber=9100; Queue='TEST'; ByteCount=$true}.GetEnumerator()) {
    $changed = $port.Clone()
    $changed[$bad.Key] = $bad.Value
    Rejected { Check-Port $changed $lpr }
}
$driver = @{Name='FF Apeos C4570 PCL 6'; PrinterEnvironment='Windows x64'; MajorVersion=3; DriverVersion=0x0007000000080003L}
$row = @{Name='FF Apeos C4570 PCL 6,3,Windows x64'; Version=3; SupportedPlatform='Windows x64'; DriverPath='C:\test\UNIDRV.DLL'}
Require ((Get-CheckedDriverPath $driver @($row)) -ceq $row.DriverPath)
Rejected { Get-CheckedDriverPath $driver @() }
Rejected { Get-CheckedDriverPath $driver @($row,$row) }
foreach ($path in '', 'UNIDRV.DLL', 'C:\test\other.dll') {
    $changed = $row.Clone()
    $changed.DriverPath = $path
    Rejected { Get-CheckedDriverPath $driver @($changed) }
}
foreach ($bad in @{Name='Other,3,Windows x64'; Version=4; SupportedPlatform='Windows NT x86'; DriverPath='\\server\share\UNIDRV.DLL'}.GetEnumerator()) {
    $changed = $row.Clone()
    $changed[$bad.Key] = $bad.Value
    Rejected { Get-CheckedDriverPath $driver @($changed) }
}
$driver.DriverVersion++
Rejected { Get-CheckedDriverPath $driver @($row) }
$device = @{ip='192.0.2.1'}
$model = @{ExposingProductName='Apeos C4571'; FinisherName='GC'}
$status = @{IPv4PrimaryAddress=$device.ip; DeviceStatus='READY'}
$stock = @{PaperTrays=@(1..5 | ForEach-Object { @{PhysicalNum=$_; Status='EMPTY'} })}
$stock.PaperTrays[2] += @{LogicalNum=3; MediumSize='A3'; MediumType='lightWeight'; Color='WHITE'; Direction='SEF'; Remaining=50}
$stock.PaperTrays[2].Status='READY'
Check-Stock $model $status $stock
$stock.PaperTrays[3] = @{PhysicalNum=4;Status='READY';MediumSize='A3'}
Rejected { Check-Stock $model $status $stock }
$stock.PaperTrays[3].Status='EMPTY'
$stock.PaperTrays[2].Remaining=0
Rejected { Check-Stock $model $status $stock }
$stock.PaperTrays[2].Remaining=50
$status.DeviceStatus='LOW_POWER'
Rejected { Check-Stock $model $status $stock }
