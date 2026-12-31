const esbuild = require("esbuild"),
  fs = require("fs");
const dest = "../cmd/vitalfork/dist";
fs.mkdirSync(dest, { recursive: true });
fs.copyFileSync("index.html", dest + "/index.html");
// Served from the app itself, because the security policy blocks other hosts.
for (const f of ["inter.woff2", "jakarta.woff2"]) fs.copyFileSync("fonts/" + f, dest + "/" + f);

esbuild.buildSync({
  entryPoints: ["app.tsx"],
  bundle: true,
  minify: true,
  outdir: dest,
  external: ["*.woff2"],
  define: { "process.env.NODE_ENV": '"production"' },
  legalComments: "eof",
});
