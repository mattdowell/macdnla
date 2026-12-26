-- MacDLNA.app is a thin launcher around the Go server in Contents/Resources.
-- It stays in the Dock, starts the server, opens the web UI, handles reopen
-- events (so clicking the app again brings the UI back), and stops the server
-- on Quit.

property helperPID : 0

on run
	my openUI()
end run

on reopen
	my openUI()
end reopen

on idle
	return 60
end idle

on quit
	if helperPID is not 0 then
		try
			do shell script "/bin/kill " & (helperPID as text)
		end try
		set helperPID to 0
	end if
	continue quit
end quit

on openUI()
	if my ensureServer() then
		open location "http://127.0.0.1:8898/"
	end if
end openUI

on ensureServer()
	if my serverIsUp() then return true

	set helperPath to POSIX path of (path to resource "macdlna")
	set logDir to POSIX path of (path to library folder from user domain)
	if logDir does not end with "/" then set logDir to logDir & "/"
	set logPath to logDir & "Logs/MacDLNA.log"
	set appPid to do shell script "echo $PPID"

	try
		set helperPID to (do shell script "MACDLNA_APP=1 MACDLNA_APP_PID=" & appPid & " /usr/bin/nohup " & quoted form of helperPath & " -no-open >> " & quoted form of logPath & " 2>&1 & echo $!") as integer
	on error errMsg
		set helperPID to 0
		display alert "MacDLNA could not start" message errMsg as critical
		return false
	end try

	repeat 40 times
		delay 0.25
		if my serverIsUp() then return true
	end repeat

	display alert "MacDLNA could not start" message "Port 8898 may already be in use. See " & logPath & " for details." as critical
	return false
end ensureServer

on serverIsUp()
	try
		do shell script "/usr/bin/curl -fsS -m 1 -o /dev/null http://127.0.0.1:8898/api/status"
		return true
	on error
		return false
	end try
end serverIsUp
