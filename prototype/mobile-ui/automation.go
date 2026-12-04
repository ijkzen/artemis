// PROTOTYPE: opt into MyGo's automation plugin so the spike can be driven
// and verified from the host (mygo build -debug). Release builds leave the
// plugin out together with the inspector.
package main

import _ "github.com/egoist/mygo/plugins/automation"
