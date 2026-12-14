module softrains-detector

go 1.25.0

require (
	github.com/sirupsen/logrus v1.9.3
	gocv.io/x/gocv v0.30.0
	golang.org/x/image v0.36.0
	softrains-detector-ai-client v0.0.0
)

replace softrains-detector-ai-client => ../softrains-detector-ai-client

require golang.org/x/sys v0.0.0-20220715151400-c0bba94af5f8 // indirect
