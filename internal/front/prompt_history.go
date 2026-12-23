package front

// PastPrompts are the SHA-256s of every built-in prompt template so far,
// the current one last. A stored prompt with one of these texts is an
// unedited built-in, which setup.UpgradeBuiltins replaces with the current
// one. Changing prompt.md means adding its new hash (the test says which).
var PastPrompts = []string{
	"c84b23acc6b17df5487f3dc904f010f868a0b51597e51a37e99d882226018d37",
	"d64961b4e1176121e50bf3df51b1b5b835162a55bfb3ca651addc058d2dad840",
	"f0ea48ee44640b01ef43b275e058ccd4122b6f8ea0ac4587dfbe37480245aa0b",
	"47fb296cbc6dd951b190cb176c7946bc5f210277fa9640ba1f2f3ced230a2093",
	"9d908f70663a04ed8e7abe2e1161748f822c5e7681ca4decd27a7276d07d1f22",
	"2f4474be85edab259963fc1acfa86ef9db6d05ada25a55515d6164a14b08ed95",
	"9bcacdcd47fb34b06687b1e3c26411310e06bf44aa43a393593345c3637d603f",
	"04df6f2b92cd8af41b76b103702a5ccb70e3adfedd54c5983591c7a594db31fc",
	"3a18b7f61302bf7c4374dba7737abed64d410da4f396a58816edcbc8cab261da",
	"369ab900c80c53750954983e3b18c27295a66546d84a7dcf634d08f452275332",
	"77750416d98b3f5a7a9792918c8ac197b8db758edec0c87d10b518b515acddeb",
	"9569a77ba36783ce9310bd6b1e07e7782aa32191e2b8a8d3210532eec380ee5b",
	"e293681f75fc4454f41258c741c5bed0ea14f79e6c966a79fb8df67bd61f004f",
	"c754b98a90615fb15f1d3b28b2cac3367b49ac90d481d5ab73713eb24c962a56",
	"54d930e58c80fc2c5b3ab309670472d8da62bf87b7ca94043a99662744b87a71",
	"d855ec2827eb9b2b9e1d571f2ecf49bf3ec51537e381a70176a96f364e35ed92",
}
