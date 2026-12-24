# PSScriptAnalyzer's settings for the Windows installer, the removal, and the
# script that reads what they left (task powershell-scripts). They run on Windows
# PowerShell 5.1, which only GitHub's Windows machine has for our tests, so on top
# of the default rules these check their syntax,
# commands, parameters and .NET types against what two systems with 5.1 have:
# the profiles that come with PSScriptAnalyzer.
@{
  IncludeDefaultRules = $true
  Rules = @{
    PSUseCompatibleSyntax = @{
      Enable = $true
      TargetVersions = @('5.1')
    }
    PSUseCompatibleCommands = @{
      Enable = $true
      TargetProfiles = @(
        'win-8_x64_10.0.14393.0_5.1.14393.2791_x64_4.0.30319.42000_framework' # Windows Server 2016
        'win-48_x64_10.0.17763.0_5.1.17763.316_x64_4.0.30319.42000_framework' # Windows 10, version 1809
      )
    }
    PSUseCompatibleTypes = @{
      Enable = $true
      TargetProfiles = @(
        'win-8_x64_10.0.14393.0_5.1.14393.2791_x64_4.0.30319.42000_framework'
        'win-48_x64_10.0.17763.0_5.1.17763.316_x64_4.0.30319.42000_framework'
      )
    }
  }
}
