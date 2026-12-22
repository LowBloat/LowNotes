Unicode true

####
## Please note: Template replacements don't work in this file. They are provided with default defines like
## mentioned underneath.
## If the keyword is not defined, "wails_tools.nsh" will populate them.
## If they are defined here, "wails_tools.nsh" will not touch them. This allows you to use this project.nsi manually
## from outside of Wails for debugging and development of the installer.
## 
## For development first make a wails nsis build to populate the "wails_tools.nsh":
## > wails build --target windows/amd64 --nsis
## Then you can call makensis on this file with specifying the path to your binary:
## For a AMD64 only installer:
## > makensis -DARG_WAILS_AMD64_BINARY=..\..\bin\app.exe
## For a ARM64 only installer:
## > makensis -DARG_WAILS_ARM64_BINARY=..\..\bin\app.exe
## For a installer with both architectures:
## > makensis -DARG_WAILS_AMD64_BINARY=..\..\bin\app-amd64.exe -DARG_WAILS_ARM64_BINARY=..\..\bin\app-arm64.exe
####
## The following information is taken from the wails_tools.nsh file, but they can be overwritten here.
####
## !define INFO_PROJECTNAME    "my-project" # Default "tmpl"
## !define INFO_COMPANYNAME    "My Company" # Default "My Company"
## !define INFO_PRODUCTNAME    "My Product Name" # Default "My Product"
## !define INFO_PRODUCTVERSION "1.0.0"     # Default "0.1.0"
## !define INFO_COPYRIGHT      "(c) Now, My Company" # Default "© 2026, My Company"
###
## !define PRODUCT_EXECUTABLE  "Application.exe"      # Default "${INFO_PROJECTNAME}.exe"
## !define UNINST_KEY_NAME     "UninstKeyInRegistry"  # Default "${INFO_COMPANYNAME}${INFO_PRODUCTNAME}"
####
## !define REQUEST_EXECUTION_LEVEL "admin"            # Default "admin"  see also https://nsis.sourceforge.io/Docs/Chapter4.html
## !define WAILS_INSTALL_SCOPE     "user"             # Default "machine" - set to "user" for per-user install ($LOCALAPPDATA) without UAC prompt
####
## Include the wails tools
####
!include "wails_tools.nsh"

# The version information for this two must consist of 4 parts
VIProductVersion "${INFO_PRODUCTVERSION}.0"
VIFileVersion    "${INFO_PRODUCTVERSION}.0"

VIAddVersionKey "CompanyName"     "${INFO_COMPANYNAME}"
VIAddVersionKey "FileDescription" "${INFO_PRODUCTNAME} Installer"
VIAddVersionKey "ProductVersion"  "${INFO_PRODUCTVERSION}"
VIAddVersionKey "FileVersion"     "${INFO_PRODUCTVERSION}"
VIAddVersionKey "LegalCopyright"  "${INFO_COPYRIGHT}"
VIAddVersionKey "ProductName"     "${INFO_PRODUCTNAME}"

# Enable HiDPI support. https://nsis.sourceforge.io/Reference/ManifestDPIAware
ManifestDPIAware true

!include "MUI.nsh"
!include "FileFunc.nsh"
!include "LogicLib.nsh"

# /UPDATE: LowNotes started this installer and is about to end (internal/updates).
# It asks nothing, shows the progress and opens the new version.
Var Updating

!macro page NAME
    !define MUI_PAGE_CUSTOMFUNCTION_PRE skipWhenUpdating
    !insertmacro MUI_PAGE_${NAME}
!macroend

!define MUI_ICON "..\icon.ico"
!define MUI_UNICON "..\icon.ico"
# !define MUI_WELCOMEFINISHPAGE_BITMAP "resources\leftimage.bmp" #Include this to add a bitmap on the left side of the Welcome Page. Must be a size of 164x314
!define MUI_FINISHPAGE_NOAUTOCLOSE # Wait on the INSTFILES page so the user can take a look into the details of the installation steps
!define MUI_ABORTWARNING # This will warn the user if they exit from the installer.

!insertmacro page WELCOME # Welcome to the installer page.
# !insertmacro MUI_PAGE_LICENSE "resources\eula.txt" # Adds a EULA page to the installer
!insertmacro page DIRECTORY # In which folder install page.
!insertmacro MUI_PAGE_INSTFILES # Installing page.
!insertmacro page FINISH # Finished installation page.

!insertmacro MUI_UNPAGE_INSTFILES # Uninstalling page

!insertmacro MUI_LANGUAGE "English" # Set the Language of the installer

## The following two statements can be used to sign the installer and the uninstaller. The path to the binaries are provided in %1
#!uninstfinalize 'signtool --file "%1"'
#!finalize 'signtool --file "%1"'

Name "${INFO_PRODUCTNAME}"
OutFile "..\..\..\bin\${INFO_PROJECTNAME}-${ARCH}-installer.exe" # Name of the installer's file.
!if "${WAILS_INSTALL_SCOPE}" == "user"
    InstallDir "$LOCALAPPDATA\Programs\${INFO_PRODUCTNAME}"
!else
    InstallDir "$PROGRAMFILES64\${INFO_COMPANYNAME}\${INFO_PRODUCTNAME}"
!endif
ShowInstDetails show # This will always show the installation details.

Function .onInit
   !insertmacro wails.checkArchitecture
   StrCpy $Updating 0
   ${GetParameters} $0
   ClearErrors
   ${GetOptions} $0 "/UPDATE" $1
   ${IfNot} ${Errors}
       StrCpy $Updating 1
   ${EndIf}
FunctionEnd

Function skipWhenUpdating
    ${If} $Updating == 1
        Abort
    ${EndIf}
FunctionEnd

Function openLowNotes
    ${If} $Updating == 1
    ${AndIf} ${FileExists} "$INSTDIR\${PRODUCT_EXECUTABLE}"
        Exec '"$INSTDIR\${PRODUCT_EXECUTABLE}"'
    ${EndIf}
FunctionEnd

Function .onInstSuccess
    Call openLowNotes
FunctionEnd

# Nothing was replaced yet: the previous version opens again.
Function .onInstFailed
    Call openLowNotes
FunctionEnd

# A program cannot be written while it runs.
Function waitForLowNotes
    StrCpy $0 0
    ${Do}
        ${IfNot} ${FileExists} "$INSTDIR\${PRODUCT_EXECUTABLE}"
            ${Break}
        ${EndIf}
        ClearErrors
        FileOpen $1 "$INSTDIR\${PRODUCT_EXECUTABLE}" a
        ${IfNot} ${Errors}
            FileClose $1
            ${Break}
        ${EndIf}
        IntOp $0 $0 + 1
        ${If} $0 > 120
            StrCpy $0 0
            MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "LowNotes is still open. Close it, also in the tray, and try again." /SD IDCANCEL IDRETRY again
            Abort
            again:
        ${EndIf}
        Sleep 250
    ${Loop}
FunctionEnd

Section
    !insertmacro wails.setShellContext

    ${If} $Updating == 1
        SetAutoClose true
    ${Else}
        !insertmacro wails.webview2runtime
    ${EndIf}
    Call waitForLowNotes

    SetOutPath $INSTDIR
    
    !insertmacro wails.files

    # What AI apps start, beside the app. One of them may be running it: a program in
    # use can be renamed, but not written.
    Delete "$INSTDIR\lownotes-mcp.old"
    ClearErrors
    Delete "$INSTDIR\lownotes-mcp.exe"
    ${If} ${Errors}
        Rename "$INSTDIR\lownotes-mcp.exe" "$INSTDIR\lownotes-mcp.old"
    ${EndIf}
    File "/oname=lownotes-mcp.exe" "${ARG_MCP_BRIDGE_BINARY}"

    ${If} $Updating == 0 # the user may have deleted them
        CreateShortcut "$SMPROGRAMS\${INFO_PRODUCTNAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}"
        CreateShortCut "$DESKTOP\${INFO_PRODUCTNAME}.lnk" "$INSTDIR\${PRODUCT_EXECUTABLE}"
    ${EndIf}

    !insertmacro wails.associateFiles
    !insertmacro wails.associateCustomProtocols
    
    !insertmacro wails.writeUninstaller
SectionEnd

Section "uninstall" 
    !insertmacro wails.setShellContext

    RMDir /r "$AppData\${PRODUCT_EXECUTABLE}" # Remove the WebView2 DataPath

    RMDir /r $INSTDIR

    Delete "$SMPROGRAMS\${INFO_PRODUCTNAME}.lnk"
    Delete "$DESKTOP\${INFO_PRODUCTNAME}.lnk"

    !insertmacro wails.unassociateFiles
    !insertmacro wails.unassociateCustomProtocols

    # What "Open with LowNotes" adds when it is on (internal/backend/openwith_windows.go).
    DeleteRegKey HKCU "Software\Classes\Directory\shell\LowNotes"
    DeleteRegKey HKCU "Software\Classes\Directory\Background\shell\LowNotes"
    DeleteRegKey HKCU "Software\Classes\SystemFileAssociations\.md\shell\LowNotes"
    DeleteRegKey HKCU "Software\Classes\SystemFileAssociations\.markdown\shell\LowNotes"

    !insertmacro wails.deleteUninstaller
SectionEnd
