package main

import (
	"os/exec"
	"testing"
)

func TestPublishPageReadiness(t *testing.T) {
	s := privacyServer(t, true)
	s.reg = nil
	doc := privacyGet(t, s, s.apiStatus, "/api/status", "Bearer tok", "")
	if string(doc["registryConfigured"]) != "false" {
		t.Fatal("missing registry should be explicit for operator")
	}
	if _, ok := privacyGet(t, s, s.apiStatus, "/api/status", "", "")["registryConfigured"]; ok {
		t.Fatal("operator flag leaked into cached status")
	}
	// Execute the actual page script with a selected file and changing network status.
	cmd := exec.Command("node", "-e", `
const fs=require("fs"),vm=require("vm"),assert=require("assert");
const elements={}, ctx={
 document:{getElementById:id=>elements[id]??={}},
 siltRender:require("./ui/render.js"),
 fetch:async()=>({ok:true,json:async()=>status}),
 setTimeout:fn=>{tick=fn}
};
let tick,status={registryConfigured:false};
const page=fs.readFileSync("ui/publish.html","utf8");
vm.runInNewContext(page.split("<script>")[1].split("</script>")[0],ctx);
ctx.pick({name:"sample",size:42});
assert(elements.go.disabled);
setImmediate(async()=>{
 assert.match(elements.readiness.textContent,/No registry/);
 status={registryConfigured:true,chain:{publishing:{needed:2,issuers:1,open:false}}};
 await tick(); assert(elements.go.disabled);
 assert.match(elements.readiness.textContent,/not open yet/);
 status.chain.publishing.open=true;
 await tick(); assert(!elements.go.disabled);
 status={registryConfigured:true};
 await tick(); assert(!elements.go.disabled);
});
`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
