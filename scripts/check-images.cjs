// Validate the actual embedded Web page in each shipped offline Docker image.
const fs=require('fs'),path=require('path'),cp=require('child_process'),assert=require('assert/strict'),crypto=require('crypto');
const root=path.resolve(__dirname,'..'),html=fs.readFileSync(path.join(root,'src/web/index.html'));
const hash=b=>crypto.createHash('sha256').update(b).digest('hex');
const digest=fs.readFileSync(path.join(root,'images/ui.sha256'),'utf8').trim().split(/\s+/)[0];
const imageTag=fs.readFileSync(path.join(root,'compose.yaml'),'utf8').match(/image:\s*(quarkmount-local:[0-9.]+)/)[1];
assert.equal(digest,hash(html),'Page checksum does not match source');
const tar=process.platform==='win32'?'tar.exe':'tar';
for(const [arch,machine] of [['amd64',62],['arm64',183]]){
 const file=path.join(root,'images/quarkmount-'+arch+'.tar');
 assert.equal(hash(fs.readFileSync(file)),fs.readFileSync(file.replace('.tar','.sha256'),'utf8').trim().split(/\s+/)[0]);
 const read=name=>cp.execFileSync(tar,['-xf',file,'-O',name],{maxBuffer:32e6});
 const manifest=JSON.parse(read('manifest.json'))[0],config=JSON.parse(read(manifest.Config));
 assert.deepEqual(manifest.RepoTags,[imageTag]);assert.equal(config.architecture,arch);assert.equal(config.config.Labels['org.opencontainers.image.version'],imageTag.split(':')[1]);
 const binary=cp.execFileSync(tar,['-xf','-','-O','quarkmount'],{input:read(manifest.Layers[0]),maxBuffer:32e6});
 assert.equal(binary.readUInt16LE(18),machine);assert(binary.indexOf(html)>=0,'Offline image embeds a different Web page: '+arch);
 console.log(arch+' image embeds the exact source UI '+digest);
}
