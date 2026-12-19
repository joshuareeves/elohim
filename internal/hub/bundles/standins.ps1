# What the tests of the two Windows scripts share (install.Tests.ps1 and
# remove.Tests.ps1, spec m1/install-bundles): how a script is run on a Linux
# machine, with stand-ins for everything it uses of Windows. A test file reads
# this with "." in its BeforeAll. $machine is its stand-in machine, with at
# least Calls, FailingCall and PowerShellEdition.

# .NET types that only work on Windows.
class FakeIdentity {
  static [bool] $IsAdministrator
  static [FakeIdentity] GetCurrent() { return [FakeIdentity]::new() }
}
class FakePrincipal {
  FakePrincipal([FakeIdentity]$identity) { }
  [bool] IsInRole([System.Security.Principal.WindowsBuiltInRole]$role) {
    return $role -eq 'Administrator' -and [FakeIdentity]::IsAdministrator
  }
}
# Where Windows itself says its folders are.
class FakeEnvironment {
  static [string] $ProgramFiles
  static [string] $SystemDirectory = 'C:\Windows\System32'
  static [string] GetFolderPath([System.Environment+SpecialFolder]$folder) {
    if ($folder -ne 'ProgramFiles') { throw "no stand-in for the folder $folder" }
    return [FakeEnvironment]::ProgramFiles
  }
}

# PowerShell looks a type's name up here before it looks for the type.
$typeAccelerators = [psobject].Assembly.GetType('System.Management.Automation.TypeAccelerators')

# Records a call as one line, with its parameters in alphabetical order, and
# then fails if the test wants that command to. A command that is a function
# of a module in Windows PowerShell doesn't see the caller's
# $ErrorActionPreference, only its own -ErrorAction.
function Add-Call {
  param([string]$Command, [System.Collections.IDictionary]$Parameters, [switch]$IsModuleFunction)
  $line = [System.Text.StringBuilder]::new($Command)
  foreach ($name in ($Parameters.Keys | Sort-Object)) {
    $value = $Parameters[$name]
    if ($value -is [switch]) { [void]$line.Append(" -$name"); continue }
    if ($value -is [System.Collections.IDictionary]) {
      $value = ($value.Keys | Sort-Object | ForEach-Object { '{0}=<{1}>' -f $_, $value[$_] }) -join ' '
    }
    [void]$line.Append(" -$name <$value>")
  }
  $machine.Calls.Add($line.ToString())
  if ($machine.FailingCall -and $line.ToString().StartsWith($machine.FailingCall)) {
    if ($IsModuleFunction) {
      $ErrorActionPreference = 'Continue'
      if ($null -ne $Parameters['ErrorAction']) { $ErrorActionPreference = $Parameters['ErrorAction'] }
    }
    Write-Error "$Command failed" -ErrorAction $ErrorActionPreference
  }
}

# Fails unless everything the script uses is either harmless or has a stand-in:
# a function of the same name or, for a type, an entry in $StandInTypes. Call
# it before the script is run for the first time. $CalledVariables are what the
# script runs besides commands: its own blocks, and programs with an alias.
function Assert-StandIn {
  param([string]$Script, [string[]]$HarmlessCommands, [string[]]$CalledVariables, [string[]]$HarmlessTypes, [hashtable]$StandInTypes)
  $parseErrors = $null
  $syntaxTree = [System.Management.Automation.Language.Parser]::ParseInput($Script, [ref]$null, [ref]$parseErrors)
  if ($parseErrors) { throw "the script doesn't parse: $($parseErrors[0])" }
  foreach ($command in $syntaxTree.FindAll({ $args[0] -is [System.Management.Automation.Language.CommandAst] }, $true)) {
    $name = $command.GetCommandName()
    $callText = $command.CommandElements[0].Extent.Text
    if ($null -eq $name) {
      # At the start is the block that the whole script is.
      $hasStandIn = $command.Extent.StartOffset -eq 0 -or $callText -in $CalledVariables
    } else {
      $hasStandIn = $name -in $HarmlessCommands -or (Get-Command -Name $name -CommandType Function -ErrorAction Ignore)
    }
    if (-not $hasStandIn) { throw "the script calls $callText, which has no stand-in" }
  }
  foreach ($type in $syntaxTree.FindAll({ $args[0] -is [System.Management.Automation.Language.TypeExpressionAst] -or
        $args[0] -is [System.Management.Automation.Language.TypeConstraintAst] }, $true)) {
    # In full, because PSScriptAnalyzer checks no type that leaves out System.
    $typeName = $type.TypeName.FullName
    if ($typeName -notin $HarmlessTypes -and -not $StandInTypes.ContainsKey($typeName)) { throw "the script uses the type $typeName, which has no stand-in" }
  }
}

# Runs the script on $machine and returns its output as lines of text, those of
# warnings with "WARNING: " before them. The script runs in strict mode, as in
# a session where that is on: it's an error there to use a variable or a
# property that doesn't exist, and nothing is an error only without it.
function Invoke-Script {
  param([string]$Script)
  # A session may have preferences of its own, which must not matter.
  $ErrorActionPreference = 'SilentlyContinue'
  $WarningPreference = 'SilentlyContinue'
  Set-StrictMode -Version Latest
  $global:LASTEXITCODE = 0
  $lines = [System.Collections.Generic.List[string]]::new()
  # The variable is constant, but not the table in it.
  $testEdition = $PSVersionTable.PSEdition
  $PSVersionTable.PSEdition = $machine.PowerShellEdition
  try {
    foreach ($record in (& ([scriptblock]::Create($Script)) *>&1)) {
      if ($record -is [System.Management.Automation.WarningRecord]) { $lines.Add("WARNING: $record") } else { $lines.Add("$record") }
    }
  } finally { $PSVersionTable.PSEdition = $testEdition }
  return , $lines
}

# Returns the warnings of the script in Constrained Language Mode. It has no
# stand-ins there. Nothing comes of that, since the script's next two checks
# refuse this machine.
function Get-ConstrainedWarning {
  param([string]$Script)
  $env:PROCESSOR_ARCHITECTURE = 'x86'
  $constrainedState = [System.Management.Automation.Runspaces.InitialSessionState]::CreateDefault2()
  $constrainedState.LanguageMode = 'ConstrainedLanguage'
  $constrainedShell = [powershell]::Create($constrainedState)
  try {
    [void]$constrainedShell.AddScript($Script).Invoke()
    foreach ($warning in $constrainedShell.Streams.Warning) { $warning.Message }
  } finally { $constrainedShell.Dispose() }
}

# Returns how many lines of the script make a part that the console would run
# when only that much of it is pasted, for each such part.
function Get-RunnablePart {
  param([string]$Script)
  $scriptLines = $Script.TrimEnd("`n").Split("`n")
  for ($pastedLineCount = 1; $pastedLineCount -lt $scriptLines.Count; $pastedLineCount++) {
    $pastedErrors = $null
    $pastedText = $scriptLines[0..($pastedLineCount - 1)] -join "`n"
    [void][System.Management.Automation.Language.Parser]::ParseInput($pastedText, [ref]$null, [ref]$pastedErrors)
    # The console waits for the rest of what is incomplete.
    if (-not ($pastedErrors | Where-Object IncompleteInput)) { $pastedLineCount }
  }
}
