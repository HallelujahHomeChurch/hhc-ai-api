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
