import jsQR from 'jsqr'
import {PNG} from 'pngjs'
import {readFileSync} from 'node:fs'
import assert from 'node:assert/strict'
const samples=readFileSync(0,'utf8').trim().split('\n').map(line=>JSON.parse(line))
for(const size of [552,324,256,232,216]){
 let passed=0
 for(const {image,payload} of samples){
  const png=PNG.sync.read(Buffer.from(image,'base64'))
  assert.equal(png.width,552)
  const data=new Uint8ClampedArray(size*size*4)
  const scale=png.width/size
  for(let y=0;y<size;y++)for(let x=0;x<size;x++){
   const i=(y*size+x)*4
   let sum=0
   for(const dy of [.25,.75])for(const dx of [.25,.75]){
    const src=(Math.floor((y+dy)*scale)*png.width+Math.floor((x+dx)*scale))*4
    sum+=png.data[src]
   }
   data[i]=data[i+1]=data[i+2]=sum/4
   data[i+3]=255
  }
  if(jsQR(data,size,size)?.data===payload)passed++
 }
 console.log(size,passed,'/',samples.length)
 if(passed!==samples.length)process.exitCode=1
}
