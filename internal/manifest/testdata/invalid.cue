schema: 1
platforms: ["linux"]
binaries: tkv: {package: "../tkv", service: {probe: ["tk", "status"], stop: ["tkv", "stop"]}}
dependencies: webctl: {description: "Drives the browser", tool: "webctl", any_of: ["webctl"]}
