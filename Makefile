.PHONY: bootstrap integration
bootstrap:
	python3 deploy/compose/init.py
integration: bootstrap
	sh deploy/compose/check.sh
