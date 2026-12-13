"""Produce a CycloneDX inventory from the modules actually linked into the release."""
import json
import subprocess

modules = {}
for name in ("offload", "offloadd"):
    meta = json.loads(subprocess.check_output(["go","version","-m","-json",f"dist/{name}-linux-amd64"]))
    for dep in meta["Deps"]:
        path = dep["Path"]
        version = dep["Version"]
        modules[path] = {"type":"library","name":path,"version": version,"purl":f"pkg:golang/{path}@{version}"}
    modules["go"] = {"type":"framework","name":"Go","version":meta["GoVersion"]}
print(json.dumps({"bomFormat":"CycloneDX","specVersion":"1.5","version":1,"components":[modules[k] for k in sorted(modules)]},indent=2))
