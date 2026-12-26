package main

import (
	"os/exec"
	"testing"
)

// The publish page shows a filename the user did not necessarily choose, and tells the user a copy
// happened. It must show the name as text, and report a copy only when the browser made one.
func TestPublishPageShowsNamesAsTextAndReportsTheCopy(t *testing.T) {
	cmd := exec.Command("node", "-e", `
const fs=require("fs"),vm=require("vm"),assert=require("assert");
const elements={},selected=[];
let allow=false;
const ctx={
 document:{getElementById:id=>elements[id]??={style:{}},createRange:()=>({selectNodeContents:el=>selected.push(el)})},
 getSelection:()=>({removeAllRanges(){},addRange(){}}),
 navigator:{clipboard:{writeText:async()=>{ if(!allow) throw new Error("blocked"); }}},
 siltRender:require("./ui/render.js"),
 FormData:class{append(){}},
 fetch:async(url)=>({ok:true,json:async()=>url==="/api/publish"
   ?{name:'<img src=x onerror=alert(1)>',placed:3,link:"silt:v1:a:b",careLink:"siltcare:v1:a:b"}
   :{registryConfigured:true}}),
 setTimeout:()=>{}
};
const page=fs.readFileSync("ui/publish.html","utf8");
vm.runInNewContext(page.split("<script>")[1].split("</script>")[0],ctx);
ctx.pick({name:"sample",size:42});
setImmediate(async()=>{
 elements.go.disabled=false;
 await elements.go.onclick();
 assert(!elements.msg.innerHTML.includes("<img"),"the filename was inserted as markup");
 assert(elements.msg.innerHTML.includes("&lt;img"),"the filename is missing");
 const box={textContent:"silt:v1:a:b",style:{}};
 await ctx.copy(box);
 assert.notEqual(box.style.borderColor,"var(--ok)","a blocked copy looked successful");
 assert.equal(selected[0],box); assert.match(elements.copynote.textContent,/blocked/);
 allow=true; await ctx.copy(box);
 assert.equal(box.style.borderColor,"var(--ok)"); assert.match(elements.copynote.textContent,/Copied/);
});
`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
