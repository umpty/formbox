PLAYWRIGHT := mcr.microsoft.com/playwright@sha256:d25b33f3d4d72b7cdc149823ebe8ced8df5d9cd2ceb543cfc92e1bfac071d2e5

.PHONY: extra screens mail spam learn

extra:
	FORMBOX_KILLS=60 FORMBOX_BUDGETS=1 go test -count=1 -v -timeout 30m -run 'Killed|FullDisk|WhenItIsFull|Budgets' ./cmd/formbox
	go test -run '^$$' -fuzz FuzzReadsWhatIsWritten -fuzztime 60s ./internal/form
	go test -run '^$$' -fuzz FuzzAnythingIsReadOrRefused -fuzztime 60s ./internal/form
	go test -run '^$$' -fuzz FuzzAnyEntryIsStoredOrRefused -fuzztime 60s ./internal/post

screens:
	CGO_ENABLED=0 GOOS=linux go build -o dist/screens/formbox ./cmd/formbox
	docker run --rm --ipc=host --volume "$(CURDIR):/project:ro" --volume "$(CURDIR)/dist/screens:/work" $(PLAYWRIGHT) \
		sh -c 'cd /work && npm install --silent --no-audit --no-fund playwright@1.65.2 axe-core@4.14.1 && node /project/scripts/screens.mjs /work/formbox /work /work/shots'

mail:
	scripts/mail-server.sh postfix
	scripts/mail-server.sh exim

spam:
	scripts/spam-data.sh dist/spam
	FORMBOX_SPAM_DATA=$(CURDIR)/dist/spam go test -count=1 -v -run MeasuresTheFilter ./internal/learn

learn:
	scripts/spam-data.sh dist/spam
	FORMBOX_LEARN=1 FORMBOX_SPAM_DATA=$(CURDIR)/dist/spam go test -count=1 -v -run MeasuresTheFilter ./internal/learn
