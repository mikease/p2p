export namespace main {

	export class AppStatus {
	    ready: boolean;
	    error?: string;
	    version: string;

	    static createFrom(source: any = {}) {
	        return new AppStatus(source);
	    }

	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ready = source["ready"];
	        this.error = source["error"];
	        this.version = source["version"];
	    }
	}

}
