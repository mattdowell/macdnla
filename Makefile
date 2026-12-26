BINARY := macdlna
APP := MacDLNA.app
LAUNCHER := launcher.applescript
PLIST := $(APP)/Contents/Info.plist
PLIST_BUDDY := /usr/libexec/PlistBuddy

.PHONY: run build app clean

run:
	go run .

build:
	go build -trimpath -o $(BINARY) .

# The .app is a stay-open AppleScript launcher around the Go binary. That gives
# double-click/reopen and Quit the behaviour Mac users expect from a GUI app.
app: build
	rm -rf "$(APP)"
	osacompile -s -o "$(APP)" "$(LAUNCHER)"
	mkdir -p "$(APP)/Contents/Resources"
	cp "$(BINARY)" "$(APP)/Contents/Resources/macdlna"
	$(PLIST_BUDDY) -c "Add :CFBundleIdentifier string local.macdlna" "$(PLIST)"
	$(PLIST_BUDDY) -c "Add :CFBundleDisplayName string MacDLNA" "$(PLIST)"
	$(PLIST_BUDDY) -c "Set :CFBundleName MacDLNA" "$(PLIST)"
	$(PLIST_BUDDY) -c "Add :CFBundleShortVersionString string 1.0" "$(PLIST)"
	$(PLIST_BUDDY) -c "Add :CFBundleVersion string 1" "$(PLIST)"
	$(PLIST_BUDDY) -c "Add :LSMinimumSystemVersion string 12.0" "$(PLIST)"
	$(PLIST_BUDDY) -c "Add :NSHighResolutionCapable bool true" "$(PLIST)"
	codesign --force --deep --sign - "$(APP)"
	codesign --verify --deep --strict "$(APP)"
	@echo "Built $(APP) - double-click it in Finder."

clean:
	rm -rf "$(BINARY)" "$(APP)"
