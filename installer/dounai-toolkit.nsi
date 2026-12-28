; 豆奶Toolkit Windows 安装包 (NSIS)
; 构建: makensis installer/dounai-toolkit.nsi   (在 ncm-converter-go 目录下)
Unicode True

!define APPNAME "豆奶Toolkit"
!define APPVERSION "v2.2.30"
!define APPVERSIONNUM "2.2.30.0"
!define PUBLISHER "Noneks"
!define EXENAME "豆奶Toolkit.exe"
!define DISTDIR "stage"
!define OUTFILE "..\..\your_files\豆奶Toolkit${APPVERSION}安装包.exe"

Name "${APPNAME} ${APPVERSION}"
OutFile "${OUTFILE}"
; 每用户安装, 不需要管理员; 安装目录可写 (日志/补帧引擎按需下载都写安装目录)
RequestExecutionLevel user
InstallDir "$LOCALAPPDATA\Programs\${APPNAME}"
InstallDirRegKey HKCU "Software\${APPNAME}" "InstallDir"
SetCompressor /FINAL lzma
SetCompressorDictSize 8
BrandingText "${APPNAME} ${APPVERSION} · 作者 ${PUBLISHER}"
VIProductVersion "${APPVERSIONNUM}"
VIAddVersionKey "ProductName" "${APPNAME}"
VIAddVersionKey "FileVersion" "${APPVERSIONNUM}"
VIAddVersionKey "CompanyName" "${PUBLISHER}"
VIAddVersionKey "FileDescription" "${APPNAME} 安装程序"
VIAddVersionKey "LegalCopyright" "Copyright (C) ${PUBLISHER}"

Icon "..\assets\dounai.ico"
UninstallIcon "..\assets\dounai.ico"
LoadLanguageFile "${NSISDIR}\Contrib\Language files\SimpChinese.nlf"
Page directory
Page instfiles
UninstPage uninstConfirm
UninstPage instfiles

Function .onInstSuccess
  MessageBox MB_YESNO|MB_ICONQUESTION "安装完成。是否立即运行 ${APPNAME}？" IDYES run IDNO done
  run:
    Exec '"$INSTDIR\${EXENAME}"'
  done:
FunctionEnd

Section "主程序 (必需)" SecMain
  SectionIn RO
  ; 覆盖升级前先结束正在运行的旧版, 避免文件占用
  nsExec::ExecToLog 'taskkill /IM "${EXENAME}" /F'
  Sleep 500
  SetOutPath "$INSTDIR"
  File "${DISTDIR}\${EXENAME}"
  File "${DISTDIR}\使用说明.txt"
  SetOutPath "$INSTDIR\engines"
  File /r "${DISTDIR}\engines\*.*"
  SetOutPath "$INSTDIR\models"
  File /r "${DISTDIR}\models\*.*"

  ; 大文件分片合并 (构建机单文件上限, 分片打包)
  nsExec::ExecToLog 'cmd /C copy /B "$INSTDIR\engines\ffmpeg.exe.part000"+"$INSTDIR\engines\ffmpeg.exe.part001"+"$INSTDIR\engines\ffmpeg.exe.part002"+"$INSTDIR\engines\ffmpeg.exe.part003"+"$INSTDIR\engines\ffmpeg.exe.part004"+"$INSTDIR\engines\ffmpeg.exe.part005" "$INSTDIR\engines\ffmpeg.exe"'
  Delete "$INSTDIR\engines\ffmpeg.exe.part000"
  Delete "$INSTDIR\engines\ffmpeg.exe.part001"
  Delete "$INSTDIR\engines\ffmpeg.exe.part002"
  Delete "$INSTDIR\engines\ffmpeg.exe.part003"
  Delete "$INSTDIR\engines\ffmpeg.exe.part004"
  Delete "$INSTDIR\engines\ffmpeg.exe.part005"
  nsExec::ExecToLog 'cmd /C copy /B "$INSTDIR\engines\ffprobe.exe.part000"+"$INSTDIR\engines\ffprobe.exe.part001"+"$INSTDIR\engines\ffprobe.exe.part002"+"$INSTDIR\engines\ffprobe.exe.part003"+"$INSTDIR\engines\ffprobe.exe.part004"+"$INSTDIR\engines\ffprobe.exe.part005" "$INSTDIR\engines\ffprobe.exe"'
  Delete "$INSTDIR\engines\ffprobe.exe.part000"
  Delete "$INSTDIR\engines\ffprobe.exe.part001"
  Delete "$INSTDIR\engines\ffprobe.exe.part002"
  Delete "$INSTDIR\engines\ffprobe.exe.part003"
  Delete "$INSTDIR\engines\ffprobe.exe.part004"
  Delete "$INSTDIR\engines\ffprobe.exe.part005"
  nsExec::ExecToLog 'cmd /C copy /B "$INSTDIR\models\vocal-separation\Kim_Vocal_2.onnx.part000"+"$INSTDIR\models\vocal-separation\Kim_Vocal_2.onnx.part001" "$INSTDIR\models\vocal-separation\Kim_Vocal_2.onnx"'
  Delete "$INSTDIR\models\vocal-separation\Kim_Vocal_2.onnx.part000"
  Delete "$INSTDIR\models\vocal-separation\Kim_Vocal_2.onnx.part001"
  nsExec::ExecToLog 'cmd /C copy /B "$INSTDIR\models\vocal-separation\UVR-MDX-NET-Voc_FT.onnx.part000"+"$INSTDIR\models\vocal-separation\UVR-MDX-NET-Voc_FT.onnx.part001" "$INSTDIR\models\vocal-separation\UVR-MDX-NET-Voc_FT.onnx"'
  Delete "$INSTDIR\models\vocal-separation\UVR-MDX-NET-Voc_FT.onnx.part000"
  Delete "$INSTDIR\models\vocal-separation\UVR-MDX-NET-Voc_FT.onnx.part001"
  nsExec::ExecToLog 'cmd /C copy /B "$INSTDIR\models\vocal-separation\UVR_MDXNET_KARA_2.onnx.part000"+"$INSTDIR\models\vocal-separation\UVR_MDXNET_KARA_2.onnx.part001" "$INSTDIR\models\vocal-separation\UVR_MDXNET_KARA_2.onnx"'
  Delete "$INSTDIR\models\vocal-separation\UVR_MDXNET_KARA_2.onnx.part000"
  Delete "$INSTDIR\models\vocal-separation\UVR_MDXNET_KARA_2.onnx.part001"
  nsExec::ExecToLog 'cmd /C copy /B "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part000"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part001"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part002"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part003"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part004"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part005"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part006"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part007"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part008"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part009"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part010"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part011"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part012"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part013"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part014"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part015"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part016"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part017"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part018"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part019"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part020"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part021"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part022"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part023"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part024"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part025"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part026"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part027"+"$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part028" "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx"'
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part000"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part001"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part002"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part003"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part004"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part005"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part006"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part007"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part008"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part009"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part010"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part011"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part012"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part013"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part014"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part015"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part016"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part017"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part018"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part019"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part020"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part021"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part022"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part023"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part024"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part025"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part026"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part027"
  Delete "$INSTDIR\models\vocal-separation\melband_roformer_kim_fp32.onnx.part028"

  ; 快捷方式
  CreateShortcut "$DESKTOP\${APPNAME}.lnk" "$INSTDIR\${EXENAME}" "" "$INSTDIR\${EXENAME}" 0
  CreateDirectory "$SMPROGRAMS\${APPNAME}"
  CreateShortcut "$SMPROGRAMS\${APPNAME}\${APPNAME}.lnk" "$INSTDIR\${EXENAME}" "" "$INSTDIR\${EXENAME}" 0
  CreateShortcut "$SMPROGRAMS\${APPNAME}\使用说明.lnk" "$INSTDIR\使用说明.txt"
  CreateShortcut "$SMPROGRAMS\${APPNAME}\卸载 ${APPNAME}.lnk" "$INSTDIR\Uninstall.exe"

  ; .ncm 文件关联 (双击 .ncm 用豆奶Toolkit 打开转换)
  WriteRegStr HKCU "Software\Classes\.ncm" "" "DounaiToolkit.NCM"
  WriteRegStr HKCU "Software\Classes\DounaiToolkit.NCM" "" "网易云音乐加密文件"
  WriteRegStr HKCU "Software\Classes\DounaiToolkit.NCM\DefaultIcon" "" "$INSTDIR\${EXENAME},0"
  WriteRegStr HKCU "Software\Classes\DounaiToolkit.NCM\shell\open\command" "" '"$INSTDIR\${EXENAME}" "%1"'

  ; 卸载信息
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  WriteRegStr HKCU "Software\${APPNAME}" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPNAME}" "DisplayName" "${APPNAME} ${APPVERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPNAME}" "DisplayVersion" "${APPVERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPNAME}" "Publisher" "${PUBLISHER}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPNAME}" "DisplayIcon" "$INSTDIR\${EXENAME}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPNAME}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPNAME}" "NoModify" 1
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPNAME}" "NoRepair" 1
  ; 估算占用 (KB): exe+engines+models 约 1.6GB
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPNAME}" "EstimatedSize" 1700000
SectionEnd

Section "Uninstall"
  nsExec::ExecToLog 'taskkill /IM "${EXENAME}" /F'
  Sleep 500
  Delete "$DESKTOP\${APPNAME}.lnk"
  RMDir /r "$SMPROGRAMS\${APPNAME}"
  DeleteRegKey HKCU "Software\Classes\DounaiToolkit.NCM"
  ReadRegStr $0 HKCU "Software\Classes\.ncm" ""
  StrCmp $0 "DounaiToolkit.NCM" 0 +2
    DeleteRegValue HKCU "Software\Classes\.ncm" ""
  RMDir /r "$INSTDIR\engines"
  RMDir /r "$INSTDIR\models"
  Delete "$INSTDIR\${EXENAME}"
  Delete "$INSTDIR\使用说明.txt"
  Delete "$INSTDIR\dounai-toolkit.log"
  Delete "$INSTDIR\dounai-toolkit-crash.log"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\${APPNAME}"
  DeleteRegKey HKCU "Software\${APPNAME}"
SectionEnd
