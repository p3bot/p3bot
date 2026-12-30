schema: 1
platforms: ["linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"]
binaries: {
	tk: {package: "./cmd/tk", skill: true}
	tkv: {package: "./cmd/tkv", service: {probe: ["tkv", "status", "--json"], stop: ["tkv", "stop"]}}
}
data: {
	xdg: tk: ["config", "state"]
	paths: ["~/.tk"]
}
dependencies: {
	browser: {
		description: "A Chromium-family browser"
		any_of: ["google-chrome", "chromium"]
		paths: darwin: ["/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"]
		obtain: {linux: "Install chromium with your package manager", darwin: "Install Google Chrome from google.com/chrome"}
	}
	webctl: {description: "Drives the browser", tool: "webctl"}
}
